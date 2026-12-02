package apiserver

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"videoassistant/backend/internal/collections"
	"videoassistant/backend/internal/config"
	"videoassistant/backend/internal/ingest"
	"videoassistant/backend/internal/paging"
	"videoassistant/backend/internal/tasks"
)

func TestTaskHistoryIsolatesTwoFailuresInTenItemBatch(t *testing.T) {
	db, _, handler := ingestFixture(t)
	_, token := registerAndLogin(t, handler, map[string]string{"account": "history-owner", "password": "fixture password"})
	_, unrelated := registerAndLogin(t, handler, map[string]string{"account": "history-other", "password": "fixture password"})
	created := request(handler, "POST", collectionsURL, token, "history-collection", map[string]string{"title": "十项批次"})
	wantStatus(t, created, 201)
	collection := readResponse[collections.Collection](t, created)
	uploads := make([]ingest.Upload, 10)
	selections := make([]ingest.Selection, 10)
	for i := range uploads {
		uploads[i] = declareUpload(t, handler, token, fmt.Sprintf("upload-%d", i), subrip, []byte(srtA))
		selections[i] = ingest.Selection{
			UploadID: uploads[i].ID, Title: fmt.Sprintf("视频 %d", i+1), SourceKind: "subtitle", ProcessingOptions: []string{"summary"},
		}
	}
	base := collectionsURL + "/" + collection.ID + "/import-batches"
	registered := request(handler, "POST", base, token, "history-batch", map[string]any{"items": selections})
	wantStatus(t, registered, 201)
	batch := readResponse[ingest.Batch](t, registered)
	path := "/api/v1/import-batches/" + batch.ID
	grantPath := "/api/v1/uploads/" + uploads[0].ID
	wantStatus(t, request(handler, "GET", grantPath, unrelated, "", nil), 404)
	resumed := request(handler, "GET", grantPath, token, "", nil)
	wantStatus(t, resumed, 200)
	wantStatus(t, putUpload(t, handler, readResponse[ingest.Upload](t, resumed), []byte(srtB)), 400)
	for _, upload := range uploads {
		wantStatus(t, putUpload(t, handler, upload, []byte(srtA)), 204)
	}
	accepted := request(handler, "POST", path+"/confirm", token, "history-confirm", nil)
	wantStatus(t, accepted, 202)
	batch = readResponse[ingest.Batch](t, accepted)
	wantStatus(t, request(handler, "GET", grantPath, token, "", nil), 409)
	if batch.Counts["queued"] != 10 {
		t.Fatalf("ten uploads were not all queued: %+v", batch.Counts)
	}
	repo := tasks.NewRepository(testGORM(t, db))
	for i, item := range batch.Items {
		attempt := claim(t, repo, loadDelivery(t, db, item.TaskIDs[0]))
		result := ingest.InspectSRT(strings.NewReader(srtA))
		if i == 2 || i == 7 {
			result = tasks.Outcome{ErrorCode: "SOURCE_MISSING"}
		}
		if err := repo.Finish(t.Context(), *attempt, result); err != nil {
			t.Fatal(err)
		}
	}
	batch = readResponse[ingest.Batch](t, request(handler, "GET", path, token, "", nil))
	if batch.Counts["succeeded"] != 8 || batch.Counts["failed"] != 2 {
		t.Fatalf("sibling tasks were affected by two failures: %+v", batch.Counts)
	}
	recentPath := "/api/v1/import-batches"
	page := readResponse[paging.Page[ingest.BatchSummary]](t, request(handler, "GET", recentPath, token, "", nil))
	if len(page.Items) != 1 || page.Items[0].ID != batch.ID || page.Items[0].ItemCount != 10 || page.Items[0].CollectionTitle != "十项批次" {
		t.Fatalf("invalid history after reloading: %+v", page)
	}
	if foreign := readResponse[paging.Page[ingest.BatchSummary]](t, request(handler, "GET", recentPath, unrelated, "", nil)); len(foreign.Items) != 0 {
		t.Fatalf("foreign batch history leaked: %+v", foreign)
	}
	failedPath := "/api/v1/tasks?status=failed&batch_id=" + batch.ID
	pageOne := readResponse[paging.Page[tasks.HistoryTask]](t, request(handler, "GET", failedPath+"&limit=1", token, "", nil))
	if len(pageOne.Items) != 1 || pageOne.NextCursor == nil || pageOne.Items[0].VideoTitle == "" {
		t.Fatalf("unexpected task history page: %+v", pageOne)
	}
	pageTwo := readResponse[paging.Page[tasks.HistoryTask]](t, request(handler, "GET", failedPath+"&limit=1&cursor="+*pageOne.NextCursor, token, "", nil))
	if len(pageTwo.Items) != 1 || pageTwo.NextCursor != nil || pageOne.Items[0].ID == pageTwo.Items[0].ID {
		t.Fatalf("pagination did not return the second failure: %+v", pageTwo)
	}
	foreign := readResponse[paging.Page[tasks.HistoryTask]](t, request(handler, "GET", failedPath, unrelated, "", nil))
	if len(foreign.Items) != 0 {
		t.Fatalf("foreign tasks leaked: %+v", foreign)
	}
	selected := batch.Items[2]
	url := "/api/v1/tasks/" + selected.TaskIDs[0]
	wantStatus(t, request(handler, "GET", url+"/attempts", unrelated, "", nil), 404)
	wantStatus(t, request(handler, "POST", url+"/retry", unrelated, "history-retry", nil), 404)
	for range 2 {
		wantStatus(t, request(handler, "POST", url+"/retry", token, "history-retry", nil), 202)
	}
	attempt := claim(t, repo, loadDelivery(t, db, selected.TaskIDs[0]))
	if err := repo.Finish(t.Context(), *attempt, ingest.InspectSRT(strings.NewReader(srtA))); err != nil {
		t.Fatal(err)
	}
	history := readResponse[struct{ Items []tasks.AttemptInfo }](t, request(handler, "GET", url+"/attempts", token, "", nil))
	if len(history.Items) != 2 || history.Items[0].Status != "succeeded" || history.Items[0].AttemptNo != 2 ||
		history.Items[1].ErrorCode == nil || *history.Items[1].ErrorCode != "SOURCE_MISSING" || history.Items[1].FinishedAt == nil {
		t.Fatalf("retry erased or changed earlier attempt history: %+v", history)
	}
	batch = readResponse[ingest.Batch](t, request(handler, "GET", path, token, "", nil))
	if batch.Counts["succeeded"] != 9 || batch.Counts["failed"] != 1 || batch.Items[7].Status != "failed" {
		t.Fatalf("retry changed another item: %+v", batch.Counts)
	}
}

type linkDownloadFunc func(context.Context, string, string, int64, int64) (string, error)

func (f linkDownloadFunc) Download(ctx context.Context, url, target string, maxBytes, maxDuration int64) (string, error) {
	return f(ctx, url, target, maxBytes, maxDuration)
}

func TestBilibiliHistoryKeepsErrorsAndEnqueuesVerifiedMP4(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg is needed for the MP4 validation fixture")
	}
	db, files, _ := ingestFixture(t)
	fixture := filepath.Join(t.TempDir(), "bilibili.mp4")
	command := exec.CommandContext(t.Context(), ffmpeg, "-nostdin", "-v", "error", "-f", "lavfi", "-i", "color=blue:s=32x32:d=1",
		"-c:v", "mpeg4", fixture)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("create MP4 fixture: %v: %s", err, output)
	}
	media, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int64
	downloader := linkDownloadFunc(func(ctx context.Context, source, target string, _, _ int64) (string, error) {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) < ingest.LinkImportRequestTimeout-11*time.Second {
			t.Error("download did not receive its full request budget")
		}
		calls.Add(1)
		switch source {
		case "https://www.bilibili.com/video/av123?p=1":
			return "", ingest.LinkFailure("LINK_LOGIN_REQUIRED")
		case "https://www.bilibili.com/video/av124?p=1":
			return "无效内容", os.WriteFile(target, []byte("not an mp4"), 0600)
		case "https://www.bilibili.com/video/BV13x41117TL?p=1":
			return "联调视频", os.WriteFile(target, media, 0600)
		default:
			return "", fmt.Errorf("unexpected URL %q", source)
		}
	})
	handler := testHandlerWithServices(t, db, io.Discard, files, nil, nil, config.AgentToolsConfig{}, downloader)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "bilibili-user", "password": "fixture password"})
	_, outsider := registerAndLogin(t, handler, map[string]string{"account": "bilibili-other", "password": "fixture password"})
	path := "/api/v1/link-imports"
	body := func(url string) ingest.LinkImportInput {
		return ingest.LinkImportInput{URL: url, ProcessingOptions: []string{"chapters", "summary"}}
	}
	wantStatus(t, request(handler, "POST", path, token, "bad-host", body("https://bilibili.com.example/video/av123")), 400)
	for _, fixture := range []struct{ url, code string }{
		{"https://www.bilibili.com/video/av123", "LINK_LOGIN_REQUIRED"},
		{"https://www.bilibili.com/video/av124", "INVALID_MEDIA"},
	} {
		response := request(handler, "POST", path, token, fixture.code, body(fixture.url))
		wantStatus(t, response, 202)
		record := readResponse[ingest.LinkImport](t, response)
		if record.Status != "failed" || record.VideoID != nil || record.ErrorCode == nil || *record.ErrorCode != fixture.code {
			t.Fatalf("download or validation failure was lost: %+v", record)
		}
	}
	good := request(handler, "POST", path, token, "good", body("http://bilibili.com/video/BV13x41117TL/?share_source=copy"))
	wantStatus(t, good, 202)
	record := readResponse[ingest.LinkImport](t, good)
	duplicate := request(handler, "POST", path, token, "good", body("https://www.bilibili.com/video/BV13x41117TL?p=1"))
	wantStatus(t, duplicate, 202)
	if record.Status != "succeeded" || record.VideoID == nil || record.Title == nil || *record.Title != "联调视频" ||
		readResponse[ingest.LinkImport](t, duplicate).ID != record.ID || calls.Load() != 3 {
		t.Fatalf("successful link was not idempotently confirmed: %+v (%d downloads)", record, calls.Load())
	}
	wantStatus(t, request(handler, "POST", path, token, "good", body("https://www.bilibili.com/video/av123")), 409)
	video := readResponse[ingest.Video](t, request(handler, "GET", "/api/v1/videos/"+*record.VideoID, token, "", nil))
	if len(video.TaskIDs) != 1 || video.Products["playback"].Status != "available" {
		t.Fatalf("link did not enter the normal media pipeline: %+v", video)
	}
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM outbox_events WHERE aggregate_id = ?", video.TaskIDs[0])
	wantStatus(t, request(handler, "GET", path, "", "", nil), 401)
	dbExec(t, db, "UPDATE link_imports SET status = 'downloading', error_code = NULL, finished_at = NULL, deadline_at = UTC_TIMESTAMP(6) WHERE owner_id = ? AND error_code = 'LINK_LOGIN_REQUIRED'", owner.ID)
	saved := readResponse[ingest.LinkImportPage](t, request(handler, "GET", path, token, "", nil))
	if !saved.Enabled || len(saved.Items) != 3 || saved.Items[0].ID != record.ID ||
		saved.Items[2].ErrorCode == nil || *saved.Items[2].ErrorCode != "LINK_INTERRUPTED" || saved.Items[2].Status != "failed" {
		t.Fatalf("link history could not recover the interrupted request: %+v", saved)
	}
	other := readResponse[ingest.LinkImportPage](t, request(handler, "GET", path, outsider, "", nil))
	if len(other.Items) != 0 {
		t.Fatalf("foreign link history leaked: %+v", other)
	}
}
