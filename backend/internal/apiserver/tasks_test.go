package apiserver

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hibiken/asynq"

	"videoassistant/backend/internal/collections"
	"videoassistant/backend/internal/ingest"
	"videoassistant/backend/internal/observability"
	"videoassistant/backend/internal/tasks"
)

func TestOutboxRecoversRedisFailureAndLostAcknowledgement(t *testing.T) {
	port := os.Getenv("TASK_TEST_REDIS_PORT")
	if port == "" {
		t.Skip("requires a disposable Redis instance")
	}
	db, files, _ := ingestFixture(t)
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	handler := testHandler(t, db, &logs, files)
	repo := tasks.NewRepository(testGORM(t, db))
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "queue-user", "password": "fixture password"})
	logs.Reset()
	video, requestID := confirmQueuedSubtitle(t, handler, token, "text/vtt", "WEBVTT\n\n00:00.000 --> 00:02.000\nQueue caption")
	delivery := loadDelivery(t, db, video.TaskIDs[0])
	taskURL := "/api/v1/tasks/" + delivery.TaskID
	trace := logger.With("request_id", requestID, "task_id", delivery.TaskID, "event_id", delivery.EventID)
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM processing_tasks WHERE id = ? AND request_id = ?", delivery.TaskID, requestID)
	trace.Info("task and outbox committed", "status", "queued")
	ctx := t.Context()
	bound, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddress := bound.Addr().String()
	_ = bound.Close()
	offline := tasks.NewBroker(redisOptions(closedAddress))
	if worked, err := tasks.DispatchOne(ctx, repo, offline); !worked || err == nil {
		t.Fatalf("expected dispatch to fail while Redis is offline, worked=%t err=%v", worked, err)
	}
	_ = offline.Close()
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM outbox_events WHERE status = 'pending' AND attempt_count = 1")
	wantTaskStatus(t, handler, taskURL, token, "queued")
	dbExec(t, db, "UPDATE outbox_events SET created_at = TIMESTAMPADD(SECOND, -30, UTC_TIMESTAMP(6)) WHERE id = ?", delivery.EventID)
	metrics := observability.MetricsHandler(db, logger)
	queued := request(metrics, "GET", "/metrics", "", "", nil)
	wantStatus(t, queued, http.StatusOK)
	if !strings.Contains(queued.Body.String(), "video_queue_waiting{queue=\"dispatch\"} 1\n") {
		t.Fatalf("missing pending dispatch in metrics: %s", queued.Body)
	}
	_, age, _ := strings.Cut(queued.Body.String(), "video_queue_oldest_seconds{queue=\"dispatch\"} ")
	age, _, _ = strings.Cut(age, "\n")
	if seconds, err := strconv.ParseFloat(age, 64); err != nil || seconds < 29 {
		t.Fatalf("invalid oldest dispatch age %q", age)
	}
	trace.Info("redis connection refused", "outbox_status", "pending", "dispatch_attempt", 1)

	options := redisOptions("127.0.0.1:" + port)
	broker := tasks.NewBroker(options)
	t.Cleanup(func() { _ = broker.Close() })
	expireDispatch(t, db, delivery.EventID)
	beforeCrash, err := repo.ClaimOutbox(ctx, time.Minute)
	if err != nil || beforeCrash == nil || beforeCrash.Delivery != delivery {
		t.Fatalf("outbox claim after broker recovery: %+v, %v", beforeCrash, err)
	}
	if err := broker.Enqueue(ctx, delivery); err != nil {
		t.Fatal(err)
	}
	trace.Info("redis received delivery before acknowledgement was lost", "dispatch_attempt", 2)
	// Simulate the publisher dying after Redis accepts the message.
	expireDispatch(t, db, delivery.EventID)
	if worked, err := tasks.DispatchOne(ctx, repo, broker); !worked || err != nil {
		t.Fatalf("resend original delivery after lost acknowledgement: %t, %v", worked, err)
	}
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM outbox_events WHERE status = 'dispatched' AND attempt_count = 3")
	trace.Info("replay acknowledged the original delivery", "outbox_status", "dispatched", "dispatch_attempt", 3)
	inspection := asynq.NewInspector(options)
	t.Cleanup(func() { _ = inspection.Close() })
	if err := inspection.DeleteTask(tasks.QueueName, delivery.EventID); err != nil {
		t.Fatal(err)
	}
	expireDispatch(t, db, delivery.EventID)
	if err := repo.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if worked, err := tasks.DispatchOne(ctx, repo, broker); !worked || err != nil {
		t.Fatalf("resend a queued delivery lost by the broker: %t, %v", worked, err)
	}
	trace.Info("recovery republished delivery removed from redis", "dispatch_attempt", 4)
	worker := asynq.NewServer(options, asynq.Config{
		Queues: map[string]int{tasks.QueueName: 1}, Concurrency: 1, TaskCheckInterval: 50 * time.Millisecond,
		ShutdownTimeout: time.Second, LogLevel: asynq.ErrorLevel,
	})
	parsed := make(chan int, 1)
	inspect := func(reader io.Reader, mime string) tasks.Outcome {
		result := ingest.InspectSubtitle(reader, mime)
		select {
		case parsed <- len(result.SubtitleCues):
		default:
		}
		return result
	}
	if err := worker.Start(tasks.NewWorker(repo, files, logger, inspect, nil)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(worker.Shutdown)
	deadline := time.Now().Add(12 * time.Second)
	for {
		task, err := repo.Get(ctx, owner.ID, delivery.TaskID)
		if err != nil {
			t.Fatal(err)
		}
		if task.Status == "succeeded" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("real worker did not finish: %+v", task)
		}
		time.Sleep(100 * time.Millisecond)
	}
	select {
	case count := <-parsed:
		if count != 1 {
			t.Fatalf("worker parsed %d cues, want 1", count)
		}
	default:
		t.Fatal("worker completed without reading the VTT")
	}
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM task_attempts WHERE status = 'succeeded'")
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM artifacts WHERE kind = 'source_verified'")
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM segments")
	if duplicate, err := repo.Claim(ctx, delivery, time.Minute); duplicate != nil || err != nil {
		t.Fatalf("a redelivery must not start a completed task: %+v, %v", duplicate, err)
	}
	worker.Shutdown()
	recovered := request(metrics, "GET", "/metrics", "", "", nil)
	wantStatus(t, recovered, http.StatusOK)
	if !strings.Contains(recovered.Body.String(), "video_queue_waiting{queue=\"dispatch\"} 0\n") ||
		!strings.Contains(recovered.Body.String(), "video_stage_retries_total{stage=\"dispatch\"} ") {
		t.Fatalf("missing recovered dispatch metrics: %s", recovered.Body)
	}
	trace.Info("finished task rejected a duplicate delivery", "attempt_count", 1, "artifact_count", 1, "segment_count", 1)
	var events []json.RawMessage
	for _, line := range bytes.Split(bytes.TrimSpace(logs.Bytes()), []byte("\n")) {
		var event struct {
			Message   string `json:"msg"`
			RequestID string `json:"request_id"`
		}
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatal(err)
		}
		if event.RequestID == requestID {
			events = append(events, append(json.RawMessage(nil), line...))
		}
	}
	if len(events) != 9 || !strings.Contains(string(events[6]), "processing attempt started") ||
		!strings.Contains(string(events[7]), "attempt recorded") {
		t.Fatalf("incomplete request-to-worker trace: %s", logs.String())
	}
	writeEngineeringEvidence(t, "fault-trace.json", events)
}

func TestWorkerStoresSubtitleSegments(t *testing.T) {
	for _, tc := range []struct {
		name, mime, source string
		cues               []tasks.SubtitleCue
	}{
		{name: "SRT", mime: subrip, source: "8\n00:00:01,250 --> 00:00:04,000\n第一行\n第二行\n\n21\n00:00:00,250 --> 00:00:01,000\n另一条",
			cues: []tasks.SubtitleCue{{StartMS: 1250, EndMS: 4000, Text: "第一行\n第二行"}, {StartMS: 250, EndMS: 1000, Text: "另一条"}}},
		{name: "VTT", mime: "text/vtt", source: "WEBVTT\n\nNOTE 不入库\n\nintro\n00:01.250 --> 00:04.000 align:start\n<v A>第一行</v> &amp; 第二行\n\n00:00:04.100 --> 00:00:05.200\n另一条",
			cues: []tasks.SubtitleCue{{StartMS: 1250, EndMS: 4000, Text: "第一行 & 第二行"}, {StartMS: 4100, EndMS: 5200, Text: "另一条"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, files, handler := ingestFixture(t)
			repo := tasks.NewRepository(testGORM(t, db))
			_, token := registerAndLogin(t, handler, map[string]string{"account": "segment-user", "password": "fixture password"})
			taskURL, delivery := queuedSubtitle(t, db, handler, token, tc.mime, tc.source)
			payload, err := json.Marshal(delivery)
			if err != nil {
				t.Fatal(err)
			}
			worker := tasks.NewWorker(repo, files, slog.New(slog.NewTextHandler(io.Discard, nil)), ingest.InspectSubtitle, nil)
			message := asynq.NewTask(tasks.EventType, payload)
			for range 2 {
				if err := worker.ProcessTask(t.Context(), message); err != nil {
					t.Fatal(err)
				}
			}
			wantTaskStatus(t, handler, taskURL, token, "succeeded")
			assertSQLCount(t, db, len(tc.cues), "SELECT COUNT(*) FROM segments")
			assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM task_attempts")
			var videoID, versionID string
			if err := db.QueryRow(`SELECT vv.video_id, vv.id FROM video_versions vv
				JOIN processing_tasks t ON t.version_id = vv.id WHERE t.id = ?`, delivery.TaskID).Scan(&videoID, &versionID); err != nil {
				t.Fatal(err)
			}
			videoReply := request(handler, "GET", "/api/v1/videos/"+videoID, token, "", nil)
			wantStatus(t, videoReply, 200)
			summary := readResponse[ingest.Video](t, videoReply).Transcript
			if summary == nil || summary.VersionID != versionID || summary.Status != "available" ||
				summary.Source != "subtitle_file" || summary.SegmentCount != len(tc.cues) {
				t.Fatalf("unexpected subtitle file summary %+v", summary)
			}
			for ordinal, want := range tc.cues {
				var got tasks.SubtitleCue
				err := db.QueryRow(`SELECT s.start_ms, s.end_ms, s.content FROM segments s
					JOIN processing_tasks t ON t.version_id = s.version_id
					JOIN artifacts a ON a.id = s.artifact_id AND a.version_id = s.version_id
					WHERE t.id = ? AND s.modality = 'transcript' AND s.ordinal = ?
					AND a.kind = 'source_verified' AND a.logical_key = 'original'`, delivery.TaskID, ordinal).
					Scan(&got.StartMS, &got.EndMS, &got.Text)
				if err != nil || got != want {
					t.Fatalf("segment %d = %+v, %v; want %+v", ordinal, got, err, want)
				}
			}
		})
	}
}

func TestVideoTranscriptUsesActiveVersion(t *testing.T) {
	db, _, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "versioned-transcript", "password": "fixture password"})
	videoID, first, active := addVideo(t, db, owner.ID), uuid.NewString(), uuid.NewString()
	dbExec(t, db, `INSERT INTO video_versions (id, video_id, revision, content_sha256, processing_config)
		VALUES (?, ?, 1, REPEAT('0', 64), '{}'), (?, ?, 2, REPEAT('1', 64), '{}')`, first, videoID, active, videoID)
	dbExec(t, db, `INSERT INTO segments (id, version_id, modality, ordinal, start_ms, end_ms, content)
		VALUES (?, ?, 'transcript', 0, 0, 1000, 'previous version')`, uuid.NewString(), first)
	path := "/api/v1/videos/" + videoID
	reply := request(handler, "GET", path, token, "", nil)
	wantStatus(t, reply, 200)
	if summary := readResponse[ingest.Video](t, reply).Transcript; summary == nil ||
		summary.VersionID != first || summary.Status != "available" || summary.SegmentCount != 1 {
		t.Fatalf("unexpected initial transcript summary %+v", summary)
	}

	dbExec(t, db, "UPDATE videos SET active_version_id = ? WHERE id = ?", active, videoID)
	reply = request(handler, "GET", path, token, "", nil)
	wantStatus(t, reply, 200)
	if summary := readResponse[ingest.Video](t, reply).Transcript; summary == nil ||
		summary.VersionID != active || summary.Status != "unavailable" || summary.SegmentCount != 0 {
		t.Fatalf("unexpected active transcript summary %+v", summary)
	}
	dbExec(t, db, "UPDATE videos SET deleted_at = UTC_TIMESTAMP(6) WHERE id = ?", videoID)
	wantStatus(t, request(handler, "GET", path, token, "", nil), 404)
}

func TestConfirmationRejectsMalformedVTTCues(t *testing.T) {
	db, _, handler := ingestFixture(t)
	_, token := registerAndLogin(t, handler, map[string]string{"account": "invalid-vtt", "password": "fixture password"})
	data := []byte("WEBVTT\n\n00:01.000 --> 00:02.000\nvalid cue\n\n00:03.000 --> 00:02.500\nbad timing")
	upload := declareUpload(t, handler, token, "authorize", "text/vtt", data)
	wantStatus(t, putUpload(t, handler, upload, data), 204)
	reply := request(handler, "POST", "/api/v1/videos", token, "confirm", map[string]string{
		"upload_id": upload.ID, "title": "Malformed VTT", "source_kind": "subtitle",
	})
	wantStatus(t, reply, 422)
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM processing_tasks")
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM segments")
}

func TestWorkerRejectsInvalidSRTWithoutPublishingSegments(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		shorten      bool
	}{
		{name: "malformed cue", source: srtA + "\n2\n缺了时间轴\n"},
		{name: "invalid text encoding", source: srtA + "\xff\n"},
		{name: "outside source duration", source: srtA, shorten: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, files, handler := ingestFixture(t)
			repo := tasks.NewRepository(testGORM(t, db))
			owner, token := registerAndLogin(t, handler, map[string]string{"account": "invalid-subtitle", "password": "fixture password"})
			_, delivery := queuedSource(t, db, handler, token, tc.source)
			if tc.shorten {
				dbExec(t, db, "UPDATE video_versions SET duration_ms = 1000")
			}
			payload, err := json.Marshal(delivery)
			if err != nil {
				t.Fatal(err)
			}
			worker := tasks.NewWorker(repo, files, slog.New(slog.NewTextHandler(io.Discard, nil)), ingest.InspectSubtitle, nil)
			if err := worker.ProcessTask(t.Context(), asynq.NewTask(tasks.EventType, payload)); err != nil {
				t.Fatal(err)
			}
			task, err := repo.Get(t.Context(), owner.ID, delivery.TaskID)
			if err != nil || task.Status != "failed" || task.ErrorCode == nil || *task.ErrorCode != "INVALID_SRT" {
				t.Fatalf("invalid subtitle task = %+v, %v", task, err)
			}
			assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM segments")
			assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM artifacts")
		})
	}
}

func TestSubtitleSegmentsRollBackWithAttempt(t *testing.T) {
	db, _, handler := ingestFixture(t)
	repo := tasks.NewRepository(testGORM(t, db))
	_, token := registerAndLogin(t, handler, map[string]string{"account": "segment-rollback", "password": "fixture password"})
	taskURL, delivery := queuedSource(t, db, handler, token, srtA)
	attempt := claim(t, repo, delivery)
	result := ingest.InspectSRT(strings.NewReader(srtA))
	dbExec(t, db, `CREATE TRIGGER fail_attempt_update BEFORE UPDATE ON task_attempts FOR EACH ROW
		SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'test attempt update failure'`)
	if err := repo.Finish(t.Context(), *attempt, result); err == nil || !strings.Contains(err.Error(), "test attempt update failure") {
		t.Fatalf("expected the final attempt update to fail, got %v", err)
	}
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM segments")
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM artifacts")
	wantTaskStatus(t, handler, taskURL, token, "running")
	dbExec(t, db, "DROP TRIGGER fail_attempt_update")
	dbExec(t, db, `CREATE TRIGGER fail_progress_insert BEFORE INSERT ON video_progress_events FOR EACH ROW
		SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'test progress event failure'`)
	if err := repo.Finish(t.Context(), *attempt, result); err == nil || !strings.Contains(err.Error(), "test progress event failure") {
		t.Fatalf("expected progress persistence to fail the same transaction, got %v", err)
	}
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM segments")
	assertSQLCount(t, db, 2, "SELECT COUNT(*) FROM video_progress_events")
	wantTaskStatus(t, handler, taskURL, token, "running")
	dbExec(t, db, "DROP TRIGGER fail_progress_insert")
	if err := repo.Finish(t.Context(), *attempt, result); err != nil {
		t.Fatal(err)
	}
	wantTaskStatus(t, handler, taskURL, token, "succeeded")
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM segments")
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM video_progress_events WHERE seq = 3")
}

func TestExpiredWorkerCannotPublishAfterRecoveryOrCancellation(t *testing.T) {
	db, _, handler := ingestFixture(t)
	repo := tasks.NewRepository(testGORM(t, db))
	_, token := registerAndLogin(t, handler, map[string]string{"account": "lease-user", "password": "fixture password"})
	_, other := registerAndLogin(t, handler, map[string]string{"account": "lease-other", "password": "fixture password"})
	taskURL, delivery := queuedSource(t, db, handler, token, srtA)
	old := claim(t, repo, delivery)
	if err := repo.Renew(t.Context(), *old, time.Minute); err != nil {
		t.Fatal(err)
	}
	dbExec(t, db, "UPDATE processing_tasks SET lease_expires_at = TIMESTAMPADD(SECOND, -1, UTC_TIMESTAMP(6)) WHERE id = ?", delivery.TaskID)
	if err := repo.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantTaskStatus(t, handler, taskURL, token, "retry_wait")
	dbExec(t, db, "UPDATE processing_tasks SET next_retry_at = UTC_TIMESTAMP(6) WHERE id = ?", delivery.TaskID)
	if err := repo.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	replacement := loadDelivery(t, db, delivery.TaskID)
	if replacement.EventID == delivery.EventID {
		t.Fatal("recovered task should have a fresh delivery")
	}
	if stale, err := repo.Claim(t.Context(), delivery, time.Minute); err != nil || stale != nil {
		t.Fatalf("stale delivery was accepted: %+v, %v", stale, err)
	}
	current := claim(t, repo, replacement)
	if current.Epoch <= old.Epoch || current.SourceKey != old.SourceKey || current.Digest != old.Digest {
		t.Fatal("retry must issue a new epoch and reuse the original source")
	}
	if old.ContentType != subrip || current.ContentType != old.ContentType {
		t.Fatal("worker should use the media type from the original upload")
	}
	result := ingest.InspectSRT(strings.NewReader(srtA))
	if err := repo.Finish(t.Context(), *old, result); !errors.Is(err, tasks.ErrLeaseLost) {
		t.Fatalf("old epoch could finish: %v", err)
	}
	wantStatus(t, request(handler, "POST", taskURL+"/cancel", other, "", nil), 404)
	reply := request(handler, "POST", taskURL+"/cancel", token, "", nil)
	wantStatus(t, reply, 202)
	if state := readResponse[tasks.Task](t, reply); state.Status != "cancel_requested" || !state.CancelRequested {
		t.Fatalf("running cancellation was not recorded: %+v", state)
	}
	if err := repo.Renew(t.Context(), *current, time.Minute); !errors.Is(err, tasks.ErrLeaseLost) {
		t.Fatalf("canceled task renewed its lease: %v", err)
	}
	if err := repo.Finish(t.Context(), *current, result); err != nil {
		t.Fatal(err)
	}
	wantTaskStatus(t, handler, taskURL, token, "cancelled")
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM artifacts")
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM segments")
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM task_attempts WHERE status = 'cancelled'")
}

func TestManualRetryKeepsTaskIdentityAndRemembersKey(t *testing.T) {
	db, _, handler := ingestFixture(t)
	repo := tasks.NewRepository(testGORM(t, db))
	_, token := registerAndLogin(t, handler, map[string]string{"account": "retry-user", "password": "fixture password"})
	taskURL, delivery := queuedSource(t, db, handler, token, srtA)
	wantStatus(t, request(handler, "POST", taskURL+"/retry", token, "retry", nil), 409)
	started := claim(t, repo, delivery)
	if err := repo.Finish(t.Context(), *started, tasks.Outcome{ErrorCode: "SOURCE_MISSING"}); err != nil {
		t.Fatal(err)
	}
	wantTaskStatus(t, handler, taskURL, token, "failed")
	for range 2 {
		reply := request(handler, "POST", taskURL+"/retry", token, "retry", nil)
		wantStatus(t, reply, 202)
		if task := readResponse[tasks.Task](t, reply); task.ID != delivery.TaskID || task.Status != "queued" || task.AttemptCount != 1 {
			t.Fatalf("invalid manual retry response: %+v", task)
		}
	}
	assertSQLCount(t, db, 2, "SELECT COUNT(*) FROM outbox_events")
	current := claim(t, repo, loadDelivery(t, db, delivery.TaskID))
	if err := repo.Finish(t.Context(), *current, ingest.InspectSRT(strings.NewReader(srtA))); err != nil {
		t.Fatal(err)
	}
	wantTaskStatus(t, handler, taskURL, token, "succeeded")
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM artifacts WHERE kind = 'source_verified'")
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM segments")
}

func TestCancelSinglePendingItemAndQueuedBatch(t *testing.T) {
	db, _, handler := ingestFixture(t)
	repo := tasks.NewRepository(testGORM(t, db))
	_, token := registerAndLogin(t, handler, map[string]string{"account": "cancel-import", "password": "fixture password"})
	first := declareUpload(t, handler, token, "authorize-a", subrip, []byte(srtA))
	second := declareUpload(t, handler, token, "authorize-b", subrip, []byte(srtB))
	view := request(handler, "POST", collectionsURL, token, "collection", map[string]string{"title": "Batch"})
	wantStatus(t, view, 201)
	group := readResponse[collections.Collection](t, view)
	view = request(handler, "POST", collectionsURL+"/"+group.ID+"/import-batches", token, "batch",
		map[string][]ingest.Selection{"items": {
			{UploadID: first.ID, Title: "First", SourceKind: "subtitle", ProcessingOptions: []string{"summary"}},
			{UploadID: second.ID, Title: "Second", SourceKind: "subtitle", ProcessingOptions: []string{"summary"}},
		}})
	wantStatus(t, view, 201)
	batch := readResponse[ingest.Batch](t, view)
	path := "/api/v1/import-batches/" + batch.ID
	firstPath := path + "/items/" + batch.Items[0].ID
	reply := request(handler, "POST", firstPath+"/cancel", token, "", nil)
	wantStatus(t, reply, 202)
	if item := readResponse[ingest.Item](t, reply); item.Status != "cancelled" || item.VersionID != nil {
		t.Fatalf("unconfirmed upload after cancellation: %+v", item)
	}
	wantStatus(t, putUpload(t, handler, first, []byte(srtA)), 204)
	wantStatus(t, putUpload(t, handler, second, []byte(srtB)), 204)
	reply = request(handler, "POST", path+"/confirm", token, "confirm", nil)
	wantStatus(t, reply, 202)
	batch = readResponse[ingest.Batch](t, reply)
	if batch.Counts["queued"] != 1 || batch.Counts["cancelled"] != 1 || len(batch.Items[1].TaskIDs) != 1 {
		t.Fatalf("confirming batch revived a canceled item: %+v", batch)
	}
	for range 2 {
		reply = request(handler, "POST", path+"/cancel", token, "", nil)
		wantStatus(t, reply, 202)
		if batch = readResponse[ingest.Batch](t, reply); batch.Counts["cancelled"] != 2 {
			t.Fatalf("batch cancellation did not affect outstanding items: %+v", batch)
		}
	}
	delivery := loadDelivery(t, db, batch.Items[1].TaskIDs[0])
	if attempt, err := repo.Claim(t.Context(), delivery, time.Minute); attempt != nil || err != nil {
		t.Fatalf("old delivery revived canceled task: %+v, %v", attempt, err)
	}
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM video_versions")
}

func queuedSource(t *testing.T, db *sql.DB, handler http.Handler, token, source string) (string, tasks.Delivery) {
	t.Helper()
	return queuedSubtitle(t, db, handler, token, subrip, source)
}

func queuedSubtitle(t *testing.T, db *sql.DB, handler http.Handler, token, mime, source string) (string, tasks.Delivery) {
	t.Helper()
	video, _ := confirmQueuedSubtitle(t, handler, token, mime, source)
	id := video.TaskIDs[0]
	return "/api/v1/tasks/" + id, loadDelivery(t, db, id)
}

func confirmQueuedSubtitle(t *testing.T, handler http.Handler, token, mime, source string) (ingest.Video, string) {
	t.Helper()
	upload := declareUpload(t, handler, token, "authorize", mime, []byte(source))
	wantStatus(t, putUpload(t, handler, upload, []byte(source)), 204)
	reply := request(handler, "POST", "/api/v1/videos", token, "confirm", map[string]string{
		"upload_id": upload.ID, "title": "Queue fixture", "source_kind": "subtitle",
	})
	wantStatus(t, reply, 202)
	video := readResponse[ingest.Video](t, reply)
	if len(video.TaskIDs) != 1 {
		t.Fatalf("single confirmation did not return the task ID: %+v", video)
	}
	return video, reply.Header().Get("X-Request-ID")
}

func loadDelivery(t *testing.T, db *sql.DB, id string) tasks.Delivery {
	t.Helper()
	delivery := tasks.Delivery{TaskID: id}
	if err := db.QueryRow("SELECT dispatch_id FROM processing_tasks WHERE id = ?", id).Scan(&delivery.EventID); err != nil {
		t.Fatal(err)
	}
	return delivery
}

func expireDispatch(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	dbExec(t, db, "UPDATE outbox_events SET next_retry_at = TIMESTAMPADD(SECOND, -1, UTC_TIMESTAMP(6)) WHERE id = ?", id)
}

func wantTaskStatus(t *testing.T, handler http.Handler, url, token, status string) {
	t.Helper()
	reply := request(handler, "GET", url, token, "", nil)
	wantStatus(t, reply, 200)
	if row := readResponse[tasks.Task](t, reply); row.Status != status {
		t.Fatalf("task status %q, want %q", row.Status, status)
	}
}

func claim(t *testing.T, repo *tasks.Repository, delivery tasks.Delivery) *tasks.Attempt {
	t.Helper()
	result, err := repo.Claim(t.Context(), delivery, time.Minute)
	if err != nil || result == nil {
		t.Fatalf("cannot claim task: %+v, %v", result, err)
	}
	return result
}

func redisOptions(address string) asynq.RedisClientOpt {
	return asynq.RedisClientOpt{
		Addr: address, DialTimeout: 150 * time.Millisecond, WriteTimeout: time.Second, ReadTimeout: time.Second,
	}
}
