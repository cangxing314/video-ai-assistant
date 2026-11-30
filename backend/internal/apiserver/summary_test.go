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

	"videoassistant/backend/internal/ingest"
	"videoassistant/backend/internal/summary"
	"videoassistant/backend/internal/tasks"
	"videoassistant/backend/internal/transcript"
)

func TestSummaryPreviewUsesOwnedStoredTranscript(t *testing.T) {
	db, files, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "summary-owner", "password": "fixture password"})
	other, _ := registerAndLogin(t, handler, map[string]string{"account": "summary-other", "password": "fixture password"})
	const first = "先理解缓存命中。"
	const second = "再比较缓存失效策略。"
	source := "1\n00:00:00,000 --> 00:00:02,000\n" + first + "\n\n2\n00:00:04,500 --> 00:00:07,000\n" + second
	_, delivery := queuedSource(t, db, handler, token, source)
	var versionID string
	if err := db.QueryRow("SELECT version_id FROM processing_tasks WHERE id = ?", delivery.TaskID).Scan(&versionID); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	var deleteDuringRequest atomic.Bool
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer fixture-key" {
			t.Errorf("unexpected summary request %s %s", r.Method, r.URL.Path)
		}
		var data struct {
			Model     string
			Messages  []struct{ Role, Content string }
			MaxTokens int `json:"max_tokens"`
		}
		if err := json.NewDecoder(r.Body).Decode(&data); err != nil || data.Model != "summary-alias" || data.MaxTokens != 512 ||
			len(data.Messages) != 2 || data.Messages[0].Role != "system" || data.Messages[1].Role != "user" {
			t.Errorf("unexpected completion request %v, %v", data, err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		want := `[{"start_ms":0,"end_ms":2000,"text":"先理解缓存命中。"},{"start_ms":4500,"end_ms":7000,"text":"再比较缓存失效策略。"}]`
		if data.Messages[1].Content != want {
			t.Errorf("model input = %q, want %q", data.Messages[1].Content, want)
		}
		if deleteDuringRequest.Load() {
			if _, err := db.Exec("UPDATE videos SET deleted_at = UTC_TIMESTAMP(6) WHERE owner_id = ?", owner.ID); err != nil {
				t.Error(err)
				http.Error(w, "fixture update failed", http.StatusInternalServerError)
				return
			}
		}
		_, _ = io.WriteString(w, `{"model":"summary-fixture","choices":[{"finish_reason":"stop","message":{"content":"课程介绍了缓存命中与失效策略。"}}]}`)
	}))
	defer model.Close()
	client, err := summary.NewClient(model.URL+"/v1/", "fixture-key", "summary-alias")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.DescribeInput(t.Context(), db, owner.ID, versionID); !errors.Is(err, transcript.ErrNoTranscript) {
		t.Fatalf("expected no transcript before preparation, got %v", err)
	}

	repo := tasks.NewRepository(testGORM(t, db))
	worker := tasks.NewWorker(repo, files, slog.New(slog.NewTextHandler(io.Discard, nil)), ingest.InspectSubtitle, nil)
	payload, err := json.Marshal(delivery)
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.ProcessTask(t.Context(), asynq.NewTask(tasks.EventType, payload)); err != nil {
		t.Fatal(err)
	}
	dbExec(t, db, `INSERT INTO segments (id, version_id, modality, ordinal, start_ms, end_ms, content)
		VALUES (?, ?, 'visual', 0, 0, 1000, 'visual data')`, uuid.NewString(), versionID)
	if _, err := client.GenerateForVersion(t.Context(), db, other.ID, versionID, ""); !errors.Is(err, transcript.ErrNoTranscript) || calls.Load() != 0 {
		t.Fatalf("unowned transcript should fail before the request, got %v (%d calls)", err, calls.Load())
	}

	input, err := client.DescribeInput(t.Context(), db, owner.ID, versionID)
	if err != nil || input.VersionID != versionID || input.RequestedModel != "summary-alias" || input.PromptRevision != 1 ||
		input.SegmentCount != 2 || len(input.Key) != 64 || len(input.TranscriptSHA256) != 64 || calls.Load() != 0 {
		t.Fatalf("unexpected input description %+v, %v (%d calls)", input, err, calls.Load())
	}
	rotated, err := summary.NewClient(model.URL+"/v1", "rotated-key", "summary-alias")
	if err != nil {
		t.Fatal(err)
	}
	if same, err := rotated.DescribeInput(t.Context(), db, owner.ID, versionID); err != nil || same != input {
		t.Fatalf("key rotation changed the input: %+v, %v", same, err)
	}
	changedModel, err := summary.NewClient(model.URL+"/v1/", "fixture-key", "other-model")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := changedModel.GenerateForVersion(t.Context(), db, owner.ID, versionID, input.Key); !errors.Is(err, summary.ErrInputChanged) || calls.Load() != 0 {
		t.Fatalf("model change should stop before the request, got %v (%d calls)", err, calls.Load())
	}
	dbExec(t, db, "UPDATE segments SET start_ms = 4600 WHERE version_id = ? AND modality = 'transcript' AND ordinal = 1", versionID)
	if _, err := client.GenerateForVersion(t.Context(), db, owner.ID, versionID, input.Key); !errors.Is(err, summary.ErrInputChanged) || calls.Load() != 0 {
		t.Fatalf("timestamp change should stop before the request, got %v (%d calls)", err, calls.Load())
	}
	dbExec(t, db, "UPDATE segments SET start_ms = 4500 WHERE version_id = ? AND modality = 'transcript' AND ordinal = 1", versionID)
	result, err := client.GenerateForVersion(t.Context(), db, owner.ID, versionID, input.Key)
	want := summary.Result{VersionID: versionID, InputKey: input.Key, Model: "summary-fixture", PromptRevision: 1, SegmentCount: 2, Summary: "课程介绍了缓存命中与失效策略。"}
	if err != nil || result != want || calls.Load() != 1 {
		t.Fatalf("unexpected preview %+v, %v (%d calls)", result, err, calls.Load())
	}
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM index_publications")
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM transcript_summaries")

	dbExec(t, db, "UPDATE segments SET content = ? WHERE version_id = ? AND modality = 'transcript' AND ordinal = 0", strings.Repeat("长", 10000), versionID)
	if _, err := client.GenerateForVersion(t.Context(), db, owner.ID, versionID, ""); err == nil || !strings.Contains(err.Error(), "too large") || calls.Load() != 1 {
		t.Fatalf("overlong transcript should fail before the request, got %v (%d calls)", err, calls.Load())
	}
	dbExec(t, db, "UPDATE segments SET content = ? WHERE version_id = ? AND modality = 'transcript' AND ordinal = 0", first, versionID)
	deleteDuringRequest.Store(true)
	if result, err := client.GenerateForVersion(t.Context(), db, owner.ID, versionID, input.Key); !errors.Is(err, transcript.ErrNoTranscript) ||
		result != (summary.Result{}) || calls.Load() != 2 {
		t.Fatalf("deleted source should withhold the generated summary, got %+v, %v (%d calls)", result, err, calls.Load())
	}
}
