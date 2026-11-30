package apiserver

import (
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"videoassistant/backend/internal/summary"
)

func TestGetVideoSummaryUsesCurrentTranscript(t *testing.T) {
	db, _, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "summary-reader", "password": "fixture password"})
	_, otherToken := registerAndLogin(t, handler, map[string]string{"account": "summary-outsider", "password": "fixture password"})
	videoID, firstVersion, secondVersion := addVideo(t, db, owner.ID), uuid.NewString(), uuid.NewString()
	firstSegment := uuid.NewString()
	dbExec(t, db, `INSERT INTO video_versions (id, video_id, revision, content_sha256, processing_config)
		VALUES (?, ?, 1, REPEAT('0', 64), '{}'), (?, ?, 2, REPEAT('1', 64), '{}')`, firstVersion, videoID, secondVersion, videoID)
	dbExec(t, db, `INSERT INTO segments (id, version_id, modality, ordinal, start_ms, end_ms, content)
		VALUES (?, ?, 'transcript', 0, 0, 1000, '初版字幕'), (?, ?, 'transcript', 0, 0, 1000, '新版本字幕')`,
		firstSegment, firstVersion, uuid.NewString(), secondVersion)

	path := "/api/v1/videos/" + videoID + "/summary"
	get := func(accessToken string) *httptest.ResponseRecorder {
		return request(handler, "GET", path, accessToken, "", nil)
	}
	assertMissing := func(accessToken string) {
		t.Helper()
		reply := get(accessToken)
		wantStatus(t, reply, http.StatusNotFound)
		wantCode(t, reply, "NOT_FOUND")
		if reply.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("missing summary response should not be cached")
		}
	}
	assertSummary := func(want summary.Result) {
		t.Helper()
		reply := get(token)
		wantStatus(t, reply, http.StatusOK)
		if got := readResponse[summary.Result](t, reply); got != want || reply.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected summary response %+v, headers %v", got, reply.Header())
		}
	}
	wantStatus(t, get(""), http.StatusUnauthorized)
	wantStatus(t, request(handler, "GET", "/api/v1/videos/invalid/summary", token, "", nil), http.StatusBadRequest)
	assertMissing(token)

	var calls atomic.Int32
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = io.WriteString(w, `{"model":"fixture-model","choices":[{"finish_reason":"stop","message":{"content":"讨论了下周安排。"}}]}`)
	}))
	defer model.Close()
	save := func(version, modelName string) summary.Result {
		t.Helper()
		client, err := summary.NewClient(model.URL+"/v1", "", modelName)
		if err != nil {
			t.Fatal(err)
		}
		result, err := client.GenerateAndSaveForVersion(t.Context(), db, owner.ID, version, "")
		if err != nil || result.Reused {
			t.Fatalf("save fixture summary %+v: %v", result, err)
		}
		return result.Result
	}
	first := save(firstVersion, "first-model")
	assertSummary(first)
	assertMissing(otherToken)
	latest := save(firstVersion, "updated-model")
	dbExec(t, db, "UPDATE transcript_summaries SET created_at = '2000-01-01' WHERE version_id = ? AND input_key = ?", firstVersion, first.InputKey)
	assertSummary(latest)

	dbExec(t, db, "UPDATE segments SET end_ms = 1500 WHERE id = ?", firstSegment)
	assertMissing(token)
	dbExec(t, db, "UPDATE segments SET end_ms = 1000 WHERE id = ?", firstSegment)
	assertSummary(latest)
	dbExec(t, db, "UPDATE videos SET active_version_id = ? WHERE id = ?", secondVersion, videoID)
	assertMissing(token)
	assertSummary(save(secondVersion, "first-model"))

	dbExec(t, db, "UPDATE videos SET deleted_at = UTC_TIMESTAMP(6) WHERE id = ?", videoID)
	assertMissing(token)
	if calls.Load() != 3 {
		t.Fatalf("summary reads should not call the model, got %d calls", calls.Load())
	}
}
