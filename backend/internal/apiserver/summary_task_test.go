package apiserver

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/hibiken/asynq"

	"videoassistant/backend/internal/collections"
	"videoassistant/backend/internal/ingest"
	"videoassistant/backend/internal/summary"
	"videoassistant/backend/internal/tasks"
)

func TestSummaryTaskFinishesWithCurrentAttemptOnly(t *testing.T) {
	db, _, handler := ingestFixture(t)
	repo := tasks.NewRepository(testGORM(t, db))
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "summary-task", "password": "fixture password"})
	upload := declareUpload(t, handler, token, "authorize", subrip, []byte(srtA))
	wantStatus(t, putUpload(t, handler, upload, []byte(srtA)), 204)
	reply := request(handler, "POST", collectionsURL, token, "collection", map[string]string{"title": "Summary batch"})
	wantStatus(t, reply, 201)
	collection := readResponse[collections.Collection](t, reply)
	reply = request(handler, "POST", collectionsURL+"/"+collection.ID+"/import-batches", token, "batch",
		map[string][]ingest.Selection{"items": {{UploadID: upload.ID, Title: "Transcript", SourceKind: "subtitle", ProcessingOptions: []string{"summary"}}}})
	wantStatus(t, reply, 201)
	batchPath := "/api/v1/import-batches/" + readResponse[ingest.Batch](t, reply).ID
	reply = request(handler, "POST", batchPath+"/confirm", token, "confirm", nil)
	wantStatus(t, reply, 202)
	item := readResponse[ingest.Batch](t, reply).Items[0]
	if item.VersionID == nil || item.VideoID == nil || len(item.TaskIDs) != 1 {
		t.Fatalf("unexpected confirmed item %+v", item)
	}
	ctx := t.Context()
	prepare := claim(t, repo, loadDelivery(t, db, item.TaskIDs[0]))
	if err := repo.Finish(ctx, *prepare, ingest.InspectSRT(strings.NewReader(srtA))); err != nil {
		t.Fatal(err)
	}
	assertBatchPrepared := func() {
		t.Helper()
		reply := request(handler, "GET", batchPath, token, "", nil)
		wantStatus(t, reply, 200)
		batch := readResponse[ingest.Batch](t, reply)
		if batch.Counts["succeeded"] != 1 || batch.Items[0].Status != "succeeded" || batch.Items[0].ErrorCode != nil {
			t.Fatalf("summary task changed the import state: %+v", batch.Items[0])
		}
	}

	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"model":"fixture-model","choices":[{"finish_reason":"stop","message":{"content":"测试摘要"}}]}`)
	}))
	defer model.Close()
	startSummary := func(modelName string) (*tasks.Attempt, tasks.Outcome) {
		t.Helper()
		client, err := summary.NewClient(model.URL+"/v1", "", modelName)
		if err != nil {
			t.Fatal(err)
		}
		input, err := client.DescribeInput(ctx, db, owner.ID, *item.VersionID)
		if err != nil {
			t.Fatal(err)
		}
		delivery := tasks.Delivery{TaskID: uuid.NewString(), EventID: uuid.NewString()}
		dbExec(t, db, `INSERT INTO processing_tasks (id, owner_id, version_id, stage, config_sha256, dispatch_id)
			VALUES (?, ?, ?, ?, ?, ?)`, delivery.TaskID, owner.ID, *item.VersionID, tasks.StageSummary, input.Key, delivery.EventID)
		attempt := claim(t, repo, delivery)
		if attempt.OwnerID != owner.ID || attempt.VersionID != *item.VersionID || attempt.InputKey != input.Key || attempt.SourceKey != "" {
			t.Fatalf("summary claim returned unexpected input %+v", attempt)
		}
		draft, err := client.PrepareDraft(ctx, db, attempt.OwnerID, attempt.VersionID, attempt.InputKey)
		if err != nil {
			t.Fatal(err)
		}
		return attempt, tasks.Outcome{Summary: &draft}
	}

	old, result := startSummary("first-model")
	assertBatchPrepared()
	dbExec(t, db, "UPDATE processing_tasks SET lease_expires_at = TIMESTAMPADD(SECOND, -1, UTC_TIMESTAMP(6)) WHERE id = ?", old.TaskID)
	if err := repo.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	dbExec(t, db, "UPDATE processing_tasks SET next_retry_at = UTC_TIMESTAMP(6) WHERE id = ?", old.TaskID)
	if err := repo.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	current := claim(t, repo, loadDelivery(t, db, old.TaskID))
	if current.Epoch <= old.Epoch || current.InputKey != old.InputKey {
		t.Fatal("the replacement attempt must retain the frozen input and acquire a new epoch")
	}
	if err := repo.Finish(ctx, *old, result); !errors.Is(err, tasks.ErrLeaseLost) {
		t.Fatalf("an expired summary attempt was allowed to finish: %v", err)
	}

	taskPath := "/api/v1/tasks/" + current.TaskID
	dbExec(t, db, `CREATE TRIGGER reject_summary_final_status BEFORE UPDATE ON task_attempts FOR EACH ROW
		SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'test summary final status failure'`)
	if err := repo.Finish(ctx, *current, result); err == nil || !strings.Contains(err.Error(), "test summary final status failure") {
		t.Fatalf("expected the final status update to fail, got %v", err)
	}
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM transcript_summaries")
	wantTaskStatus(t, handler, taskPath, token, "running")
	dbExec(t, db, "DROP TRIGGER reject_summary_final_status")
	if err := repo.Finish(ctx, *current, result); err != nil {
		t.Fatal(err)
	}
	wantTaskStatus(t, handler, taskPath, token, "succeeded")
	reply = request(handler, "GET", "/api/v1/videos/"+*item.VideoID+"/summary", token, "", nil)
	wantStatus(t, reply, 200)
	if saved := readResponse[summary.Result](t, reply); saved.InputKey != current.InputKey || saved.Summary != "测试摘要" {
		t.Fatalf("unexpected saved summary %+v", saved)
	}

	cancelled, result := startSummary("cancel-model")
	taskPath = "/api/v1/tasks/" + cancelled.TaskID
	wantStatus(t, request(handler, "POST", taskPath+"/cancel", token, "", nil), 202)
	if err := repo.Finish(ctx, *cancelled, result); err != nil {
		t.Fatal(err)
	}
	wantTaskStatus(t, handler, taskPath, token, "cancelled")

	changed, result := startSummary("changed-model")
	dbExec(t, db, "UPDATE segments SET content = '修订后文字稿' WHERE version_id = ? AND modality = 'transcript'", changed.VersionID)
	if err := repo.Finish(ctx, *changed, result); err != nil {
		t.Fatal(err)
	}
	if task, err := repo.Get(ctx, owner.ID, changed.TaskID); err != nil || task.Status != "failed" || task.ErrorCode == nil || *task.ErrorCode != "SUMMARY_INPUT_CHANGED" {
		t.Fatalf("changed input should fail the summary task, got %+v, %v", task, err)
	}

	revoked, result := startSummary("revoked-model")
	dbExec(t, db, "UPDATE users SET status = 'disabled' WHERE id = ?", owner.ID)
	if err := repo.Finish(ctx, *revoked, result); err != nil {
		t.Fatal(err)
	}
	dbExec(t, db, "UPDATE users SET status = 'active' WHERE id = ?", owner.ID)
	wantTaskStatus(t, handler, "/api/v1/tasks/"+revoked.TaskID, token, "cancelled")
	assertBatchPrepared()
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM transcript_summaries")
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM artifacts WHERE kind = 'source_verified'")
}

func TestWorkerRunsSummaryWithFrozenInput(t *testing.T) {
	db, files, handler := ingestFixture(t)
	repo := tasks.NewRepository(testGORM(t, db))
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "summary-worker", "password": "fixture password"})
	ctx := t.Context()
	_, delivery := queuedSource(t, db, handler, token, srtA)
	prepare := claim(t, repo, delivery)
	if err := repo.Finish(ctx, *prepare, ingest.InspectSRT(strings.NewReader(srtA))); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var input struct{ Model string }
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected completion request: %v", err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if input.Model == "incomplete" {
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, "{}")
			return
		}
		_, _ = io.WriteString(w, `{"model":"fixture-model","choices":[{"finish_reason":"stop","message":{"content":"字幕摘要。"}}]}`)
	}))
	defer model.Close()
	baseWorker := tasks.NewWorker(repo, files, slog.New(slog.NewTextHandler(io.Discard, nil)), ingest.InspectSubtitle, nil)
	configured := func(modelName string) (*tasks.Worker, string) {
		t.Helper()
		client, err := summary.NewClient(model.URL+"/v1", "", modelName)
		if err != nil {
			t.Fatal(err)
		}
		input, err := client.DescribeInput(ctx, db, owner.ID, prepare.VersionID)
		if err != nil {
			t.Fatal(err)
		}
		return baseWorker.WithSummaryClient(client), input.Key
	}
	process := func(worker *tasks.Worker, inputKey, status, code string) {
		t.Helper()
		delivery := tasks.Delivery{TaskID: uuid.NewString(), EventID: uuid.NewString()}
		dbExec(t, db, `INSERT INTO processing_tasks (id, owner_id, version_id, stage, config_sha256, dispatch_id)
			VALUES (?, ?, ?, ?, ?, ?)`, delivery.TaskID, owner.ID, prepare.VersionID, tasks.StageSummary, inputKey, delivery.EventID)
		payload, err := json.Marshal(delivery)
		if err != nil {
			t.Fatal(err)
		}
		message := asynq.NewTask(tasks.EventType, payload)
		for range 2 {
			if err := worker.ProcessTask(ctx, message); err != nil {
				t.Fatal(err)
			}
		}
		task, err := repo.Get(ctx, owner.ID, delivery.TaskID)
		gotCode := ""
		if task.ErrorCode != nil {
			gotCode = *task.ErrorCode
		}
		if err != nil || task.Status != status || gotCode != code || task.AttemptCount != 1 {
			t.Fatalf("unexpected task state %+v, %v; want %s %s", task, err, status, code)
		}
	}

	worker, key := configured("summary")
	process(baseWorker, strings.Repeat("a", 64), "failed", "SUMMARY_MODEL_NOT_CONFIGURED")
	process(worker, "", "failed", "SUMMARY_INPUT_CHANGED")
	process(worker, strings.Repeat("b", 64), "failed", "SUMMARY_INPUT_CHANGED")
	if calls.Load() != 0 {
		t.Fatal("invalid summary tasks called the model")
	}
	process(worker, key, "succeeded", "")
	brokenWorker, brokenKey := configured("incomplete")
	process(brokenWorker, brokenKey, "failed", "SUMMARY_MODEL_RESPONSE_UNKNOWN")
	if calls.Load() != 2 {
		t.Fatalf("expected exactly two model requests, got %d", calls.Load())
	}
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM transcript_summaries")
}
