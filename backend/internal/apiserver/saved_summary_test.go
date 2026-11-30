package apiserver

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"videoassistant/backend/internal/summary"
	"videoassistant/backend/internal/transcript"
)

func TestSavedSummaryReusesMatchingInput(t *testing.T) {
	db, _, handler := ingestFixture(t)
	owner, _ := registerAndLogin(t, handler, map[string]string{"account": "save-summary", "password": "fixture password"})
	other, _ := registerAndLogin(t, handler, map[string]string{"account": "other-summary-viewer", "password": "fixture password"})
	videoID, versionID, segmentID := addVideo(t, db, owner.ID), uuid.NewString(), uuid.NewString()
	dbExec(t, db, `INSERT INTO video_versions (id, video_id, revision, content_sha256, processing_config)
		VALUES (?, ?, 1, REPEAT('0', 64), '{}')`, versionID, videoID)
	dbExec(t, db, `INSERT INTO segments (id, version_id, modality, ordinal, start_ms, end_ms, content)
		VALUES (?, ?, 'transcript', 0, 0, 1000, '第一版文字稿')`, segmentID, versionID)

	var calls atomic.Int32
	var reviseDuringRequest atomic.Bool
	bothStarted := make(chan struct{})
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := calls.Add(1)
		if call == 2 {
			close(bothStarted)
		}
		select {
		case <-bothStarted:
		case <-r.Context().Done():
			return
		}
		if reviseDuringRequest.Load() {
			if _, err := db.ExecContext(r.Context(), "UPDATE segments SET content = '调用期间改稿' WHERE id = ?", segmentID); err != nil {
				t.Error(err)
				http.Error(w, "fixture update failed", http.StatusInternalServerError)
				return
			}
		}
		_, _ = fmt.Fprintf(w, `{"model":"fixture-model","choices":[{"finish_reason":"stop","message":{"content":"摘要 %d"}}]}`, call)
	}))
	defer model.Close()
	client, err := summary.NewClient(model.URL+"/v1", "", "fixture-alias")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	input, err := client.DescribeInput(ctx, db, owner.ID, versionID)
	if err != nil {
		t.Fatal(err)
	}

	// 两次模型请求都启动后才返回不同的摘要，验证数据库只保留先提交的那条。
	type attempt struct {
		result summary.SavedResult
		err    error
	}
	completed := make(chan attempt, 2)
	for range 2 {
		go func() {
			result, err := client.GenerateAndSaveForVersion(ctx, db, owner.ID, versionID, input.Key)
			completed <- attempt{result, err}
		}()
	}
	first, second := <-completed, <-completed
	if first.err != nil || second.err != nil || first.result.Result != second.result.Result ||
		first.result.Reused == second.result.Reused || first.result.InputKey != input.Key || first.result.Model != "fixture-model" {
		t.Fatalf("concurrent saves returned %+v and %+v", first, second)
	}
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM transcript_summaries")
	if saved, err := client.GenerateAndSaveForVersion(ctx, db, owner.ID, versionID, input.Key); err != nil ||
		!saved.Reused || saved.Result != first.result.Result || calls.Load() != 2 {
		t.Fatalf("stored summary should be reused without a model call, got %+v, %v (%d calls)", saved, err, calls.Load())
	}
	if _, err := client.GenerateAndSaveForVersion(ctx, db, other.ID, versionID, input.Key); !errors.Is(err, transcript.ErrNoTranscript) || calls.Load() != 2 {
		t.Fatalf("different owner was able to read the summary: %v (%d calls)", err, calls.Load())
	}

	dbExec(t, db, "UPDATE segments SET content = '第二版文字稿' WHERE id = ?", segmentID)
	if _, err := client.GenerateAndSaveForVersion(ctx, db, owner.ID, versionID, input.Key); !errors.Is(err, summary.ErrInputChanged) || calls.Load() != 2 {
		t.Fatalf("old key should stop before the request, got %v (%d calls)", err, calls.Load())
	}
	if saved, err := client.GenerateAndSaveForVersion(ctx, db, owner.ID, versionID, ""); err != nil || saved.Reused ||
		saved.InputKey == input.Key || calls.Load() != 3 {
		t.Fatalf("changed text should save a new result, got %+v, %v (%d calls)", saved, err, calls.Load())
	}

	dbExec(t, db, "UPDATE segments SET content = '第三版文字稿' WHERE id = ?", segmentID)
	reviseDuringRequest.Store(true)
	if saved, err := client.GenerateAndSaveForVersion(ctx, db, owner.ID, versionID, ""); !errors.Is(err, summary.ErrInputChanged) ||
		saved != (summary.SavedResult{}) || calls.Load() != 4 {
		t.Fatalf("late response should be discarded, got %+v, %v (%d calls)", saved, err, calls.Load())
	}
	assertSQLCount(t, db, 2, "SELECT COUNT(*) FROM transcript_summaries")
}

func TestSummaryDraftUsesCallerTransaction(t *testing.T) {
	db, _, handler := ingestFixture(t)
	owner, _ := registerAndLogin(t, handler, map[string]string{"account": "draft-summary", "password": "fixture password"})
	videoID, versionID, taskID := addVideo(t, db, owner.ID), uuid.NewString(), uuid.NewString()
	dbExec(t, db, `INSERT INTO video_versions (id, video_id, revision, content_sha256, processing_config)
		VALUES (?, ?, 1, REPEAT('0', 64), '{}')`, versionID, videoID)
	dbExec(t, db, `INSERT INTO segments (id, version_id, modality, ordinal, start_ms, end_ms, content)
		VALUES (?, ?, 'transcript', 0, 0, 1000, '会议安排')`, uuid.NewString(), versionID)

	var calls atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, `{"model":"fixture-model","choices":[{"finish_reason":"stop","message":{"content":"会议讨论了下周安排。"}}]}`)
	}))
	defer model.Close()
	client, err := summary.NewClient(model.URL+"/v1", "", "summary-model")
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	input, err := client.DescribeInput(ctx, db, owner.ID, versionID)
	if err != nil {
		t.Fatal(err)
	}
	dbExec(t, db, `INSERT INTO processing_tasks (id, owner_id, version_id, stage, config_sha256, status)
		VALUES (?, ?, ?, 'summary', ?, 'running')`, taskID, owner.ID, versionID, input.Key)
	draft, err := client.PrepareDraft(ctx, db, owner.ID, versionID, input.Key)
	if err != nil {
		t.Fatal(err)
	}
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM transcript_summaries")

	gormDB := testGORM(t, db).WithContext(ctx)
	complete := func(finishErr error) error {
		return gormDB.Transaction(func(tx *gorm.DB) error {
			sqlTx, ok := tx.Statement.ConnPool.(summary.Transaction)
			if !ok {
				return errors.New("expected an active SQL transaction")
			}
			if _, err := draft.Store(ctx, sqlTx, owner.ID, versionID, "wrong-key"); !errors.Is(err, summary.ErrInputChanged) {
				return fmt.Errorf("different task input key was accepted: %v", err)
			}
			stored, err := draft.Store(ctx, sqlTx, owner.ID, versionID, input.Key)
			if err != nil || stored.Reused || stored.InputKey != input.Key {
				return fmt.Errorf("unexpected stored summary %+v, %v", stored, err)
			}
			if err := tx.Table("processing_tasks").Where("id = ?", taskID).Update("status", "succeeded").Error; err != nil {
				return err
			}
			return finishErr
		})
	}
	failure := errors.New("failed after writing the task status")
	if err := complete(failure); !errors.Is(err, failure) {
		t.Fatalf("expected transaction to fail after both writes: %v", err)
	}
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM transcript_summaries")
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM processing_tasks WHERE stage = 'summary' AND status = 'running'")

	// 先建立一个旧快照，再让另一事务提交，模拟调用方已经读过其它业务数据。
	previousView, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer previousView.Rollback()
	var count int
	if err := previousView.QueryRowContext(ctx, "SELECT COUNT(*) FROM transcript_summaries").Scan(&count); err != nil || count != 0 {
		t.Fatalf("unexpected summary count %d in initial snapshot: %v", count, err)
	}
	if err := complete(nil); err != nil {
		t.Fatal(err)
	}
	stored, err := draft.Store(ctx, previousView, owner.ID, versionID, input.Key)
	if err != nil || !stored.Reused || stored.Summary != "会议讨论了下周安排。" || calls.Load() != 1 {
		t.Fatalf("expected reuse in a transaction with an old snapshot, got %+v, %v (%d calls)", stored, err, calls.Load())
	}
	if err := previousView.Commit(); err != nil {
		t.Fatal(err)
	}
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM transcript_summaries")
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM processing_tasks WHERE stage = 'summary' AND status = 'succeeded'")
}
