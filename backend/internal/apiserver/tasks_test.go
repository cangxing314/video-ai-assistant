package apiserver

import (
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/hibiken/asynq"

	"videoassistant/backend/internal/collections"
	"videoassistant/backend/internal/ingest"
	"videoassistant/backend/internal/tasks"
)

func TestOutboxRecoversRedisFailureAndLostAcknowledgement(t *testing.T) {
	port := os.Getenv("TASK_TEST_REDIS_PORT")
	if port == "" {
		t.Skip("requires a disposable Redis instance")
	}
	db, files, handler := ingestFixture(t)
	repo := tasks.NewRepository(testGORM(t, db))
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "queue-user", "password": "fixture password"})
	taskURL, delivery := queuedSource(t, db, handler, token)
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
	// Simulate the publisher dying after Redis accepts the message.
	expireDispatch(t, db, delivery.EventID)
	if worked, err := tasks.DispatchOne(ctx, repo, broker); !worked || err != nil {
		t.Fatalf("resend original delivery after lost acknowledgement: %t, %v", worked, err)
	}
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM outbox_events WHERE status = 'dispatched' AND attempt_count = 3")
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
	worker := asynq.NewServer(options, asynq.Config{
		Queues: map[string]int{tasks.QueueName: 1}, Concurrency: 1, TaskCheckInterval: 50 * time.Millisecond,
		ShutdownTimeout: time.Second, LogLevel: asynq.ErrorLevel,
	})
	if err := worker.Start(tasks.NewWorker(repo, files, slog.New(slog.NewTextHandler(io.Discard, nil)))); err != nil {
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
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM task_attempts WHERE status = 'succeeded'")
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM artifacts WHERE kind = 'source_verified'")
	if duplicate, err := repo.Claim(ctx, delivery, time.Minute); duplicate != nil || err != nil {
		t.Fatalf("a redelivery must not start a completed task: %+v, %v", duplicate, err)
	}
}

func TestExpiredWorkerCannotPublishAfterRecoveryOrCancellation(t *testing.T) {
	db, _, handler := ingestFixture(t)
	repo := tasks.NewRepository(testGORM(t, db))
	_, token := registerAndLogin(t, handler, map[string]string{"account": "lease-user", "password": "fixture password"})
	_, other := registerAndLogin(t, handler, map[string]string{"account": "lease-other", "password": "fixture password"})
	taskURL, delivery := queuedSource(t, db, handler, token)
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
	if err := repo.Finish(t.Context(), *old, tasks.Outcome{}); !errors.Is(err, tasks.ErrLeaseLost) {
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
	if err := repo.Finish(t.Context(), *current, tasks.Outcome{}); err != nil {
		t.Fatal(err)
	}
	wantTaskStatus(t, handler, taskURL, token, "cancelled")
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM artifacts")
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM task_attempts WHERE status = 'cancelled'")
}

func TestManualRetryKeepsTaskIdentityAndRemembersKey(t *testing.T) {
	db, _, handler := ingestFixture(t)
	repo := tasks.NewRepository(testGORM(t, db))
	_, token := registerAndLogin(t, handler, map[string]string{"account": "retry-user", "password": "fixture password"})
	taskURL, delivery := queuedSource(t, db, handler, token)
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
	if err := repo.Finish(t.Context(), *current, tasks.Outcome{}); err != nil {
		t.Fatal(err)
	}
	wantTaskStatus(t, handler, taskURL, token, "succeeded")
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM artifacts WHERE kind = 'source_verified'")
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

func queuedSource(t *testing.T, db *sql.DB, handler http.Handler, token string) (string, tasks.Delivery) {
	t.Helper()
	upload := declareUpload(t, handler, token, "authorize", subrip, []byte(srtA))
	wantStatus(t, putUpload(t, handler, upload, []byte(srtA)), 204)
	reply := request(handler, "POST", "/api/v1/videos", token, "confirm", map[string]string{
		"upload_id": upload.ID, "title": "Queue fixture", "source_kind": "subtitle",
	})
	wantStatus(t, reply, 202)
	video := readResponse[ingest.Video](t, reply)
	if len(video.TaskIDs) != 1 {
		t.Fatalf("single confirmation did not return the task ID: %+v", video)
	}
	id := video.TaskIDs[0]
	return "/api/v1/tasks/" + id, loadDelivery(t, db, id)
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
