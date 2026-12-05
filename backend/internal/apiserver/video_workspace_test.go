package apiserver

import (
	"bufio"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"
	"github.com/hibiken/asynq"

	"videoassistant/backend/internal/ingest"
	"videoassistant/backend/internal/tasks"
	"videoassistant/backend/migrations"
)

func TestWorkspaceServesOnlyPublicAssets(t *testing.T) {
	fs := fstest.MapFS{
		"index.html":                   {Data: []byte("<h1>Video workspace</h1>")},
		"styles.css":                   {Data: []byte("body {}")},
		"coast.webp":                   {Data: []byte("RIFF\x04\x00\x00\x00WEBP")},
		"dist/app.js":                  {Data: []byte("export {}")},
		"dist/auth.js":                 {Data: []byte("export {}")},
		"dist/upload.js":               {Data: []byte("export {}")},
		"dist/transcript.js":           {Data: []byte("export {}")},
		"dist/protocol.js":             {Data: []byte("export {}")},
		"dist/collection-workspace.js": {Data: []byte("export {}")},
		"dist/task-center.js":          {Data: []byte("export {}")},
		"dist/evaluation.js":           {Data: []byte("export {}")},
		"private.txt":                  {Data: []byte("private")},
	}
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/status" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.NotFound(w, r)
	})
	handler := WithWorkspace(api, fs)
	index := request(handler, "GET", "/?video=example", "", "", nil)
	wantStatus(t, index, 200)
	if index.Header().Get("Content-Security-Policy") == "" || !strings.Contains(index.Body.String(), "Video workspace") {
		t.Fatal("workspace content or its security policy is missing")
	}
	wantStatus(t, request(handler, "GET", "/workspace/app.js", "", "", nil), 200)
	cover := request(handler, "GET", "/workspace/coast.webp", "", "", nil)
	wantStatus(t, cover, 200)
	if !strings.HasPrefix(cover.Header().Get("Content-Type"), "image/webp") {
		t.Fatal("workspace cover must be served as a WebP image")
	}
	wantStatus(t, request(handler, "GET", "/workspace/auth.js", "", "", nil), 200)
	wantStatus(t, request(handler, "GET", "/workspace/upload.js", "", "", nil), 200)
	wantStatus(t, request(handler, "GET", "/workspace/transcript.js", "", "", nil), 200)
	wantStatus(t, request(handler, "GET", "/workspace/protocol.js", "", "", nil), 200)
	wantStatus(t, request(handler, "GET", "/workspace/collection-workspace.js", "", "", nil), 200)
	wantStatus(t, request(handler, "GET", "/workspace/task-center.js", "", "", nil), 200)
	wantStatus(t, request(handler, "GET", "/workspace/evaluation.js", "", "", nil), 200)
	wantStatus(t, request(handler, "GET", "/workspace/private.txt", "", "", nil), 404)
	wantStatus(t, request(handler, "GET", "/api/v1/status", "", "", nil), 204)
}

func TestPlaybackRangeUsesCurrentAuthorizedMP4(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg is needed to create a source fixture")
	}
	db, _, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "player-owner", "password": "test password"})
	_, otherToken := registerAndLogin(t, handler, map[string]string{"account": "player-other", "password": "test password"})
	path := filepath.Join(t.TempDir(), "fixture.mp4")
	command := exec.CommandContext(t.Context(), ffmpeg, "-nostdin", "-v", "error", "-f", "lavfi", "-i", "color=blue:s=32x32:d=1", "-c:v", "mpeg4", path)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generate fixture: %v: %s", err, output)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	upload := declareUpload(t, handler, token, "playback-source", "video/mp4", content)
	wantStatus(t, putUpload(t, handler, upload, content), 204)
	submit := request(handler, "POST", "/api/v1/videos", token, "playback-source",
		ingest.Selection{UploadID: upload.ID, Title: "Original", SourceKind: "video", ProcessingOptions: []string{"chapters"}})
	wantStatus(t, submit, 202)
	video := readResponse[ingest.Video](t, submit)
	if video.Products["playback"].Status != "available" || video.Products["chapters"].Status != "waiting" {
		t.Fatalf("playback must be independent from text products: %+v", video.Products)
	}
	path = "/api/v1/videos/" + video.ID + "/playback"
	wantStatus(t, request(handler, "GET", path, "", "", nil), 401)
	wantStatus(t, request(handler, "GET", path, otherToken, "", nil), 404)
	issued := request(handler, "GET", path, token, "", nil)
	wantStatus(t, issued, 200)
	grant := readResponse[ingest.Playback](t, issued)
	if grant.VersionID != video.Transcript.VersionID || time.Until(grant.ExpiresAt) <= 14*time.Minute {
		t.Fatalf("invalid playback grant %+v", grant)
	}
	ranged := func(url, value string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("GET", url, nil)
		req.Header.Set("Range", value)
		reply := httptest.NewRecorder()
		handler.ServeHTTP(reply, req)
		return reply
	}
	reply := ranged(grant.URL, "bytes=7-42")
	wantStatus(t, reply, 206)
	if reply.Header().Get("Content-Range") != fmt.Sprintf("bytes 7-42/%d", len(content)) ||
		reply.Header().Get("Content-Type") != "video/mp4" || reply.Header().Get("Cache-Control") != "private, no-store" ||
		reply.Body.String() != string(content[7:43]) {
		t.Fatalf("unexpected MP4 range headers: %v", reply.Header())
	}
	head := request(handler, "HEAD", grant.URL, "", "", nil)
	wantStatus(t, head, 200)
	if head.Body.Len() != 0 || head.Header().Get("Accept-Ranges") != "bytes" {
		t.Fatalf("unexpected playback HEAD: %v", head.Header())
	}
	wantStatus(t, ranged(grant.URL, "bytes=99999999999-"), 416)
	wantStatus(t, ranged(grant.URL+"00", "bytes=0-2"), 404)
	wantStatus(t, ranged(strings.Replace(grant.URL, video.ID, uuid.NewString(), 1), "bytes=0-2"), 404)

	dbExec(t, db, "UPDATE users SET status = 'disabled' WHERE id = ?", owner.ID)
	wantStatus(t, ranged(grant.URL, "bytes=0-2"), 404)
	dbExec(t, db, "UPDATE users SET status = 'active' WHERE id = ?", owner.ID)
	version := uuid.NewString()
	dbExec(t, db, `INSERT INTO video_versions (id, video_id, revision, content_sha256, processing_config)
		VALUES (?, ?, 2, REPEAT('b', 64), '{}')`, version, video.ID)
	dbExec(t, db, "UPDATE videos SET active_version_id = ? WHERE id = ?", version, video.ID)
	wantStatus(t, ranged(grant.URL, "bytes=0-2"), 404)
	wantStatus(t, request(handler, "GET", path, token, "", nil), 404)
	pinnedPath := path + "?version_id=" + grant.VersionID
	wantStatus(t, request(handler, "GET", pinnedPath, "", "", nil), 401)
	wantStatus(t, request(handler, "GET", pinnedPath, otherToken, "", nil), 404)
	wantStatus(t, request(handler, "GET", path+"?version_id=wrong", token, "", nil), 400)
	issued = request(handler, "GET", pinnedPath, token, "", nil)
	wantStatus(t, issued, 200)
	pinned := readResponse[ingest.Playback](t, issued)
	reply = ranged(pinned.URL, "bytes=7-42")
	wantStatus(t, reply, 206)
	if pinned.VersionID != grant.VersionID || reply.Body.String() != string(content[7:43]) {
		t.Fatal("pinned citation opened the wrong version")
	}
	dbExec(t, db, "UPDATE videos SET deleted_at = UTC_TIMESTAMP(6) WHERE id = ?", video.ID)
	wantStatus(t, ranged(pinned.URL, "bytes=0-2"), 404)
}

func TestVideoProgressAndChaptersSurviveDisconnect(t *testing.T) {
	db, files, handler := ingestFixture(t)
	_, token := registerAndLogin(t, handler, map[string]string{"account": "progress-owner", "password": "test password"})
	_, otherToken := registerAndLogin(t, handler, map[string]string{"account": "progress-other", "password": "test password"})
	content := []byte("1\n00:00:01,250 --> 00:00:03,000\n课前预习\n\n2\n00:00:25,000 --> 00:00:27,000\n课堂练习\n")
	upload := declareUpload(t, handler, token, "outline-source", subrip, content)
	wantStatus(t, putUpload(t, handler, upload, content), 204)
	submitted := request(handler, "POST", "/api/v1/videos", token, "outline-source",
		ingest.Selection{UploadID: upload.ID, Title: "Outline", SourceKind: "subtitle", ProcessingOptions: []string{"chapters"}})
	wantStatus(t, submitted, 202)
	accepted := readResponse[ingest.Video](t, submitted)
	path, version := "/api/v1/videos/"+accepted.ID, accepted.Transcript.VersionID
	wantStatus(t, request(handler, "GET", path+"/playback", token, "", nil), 404)
	wantStatus(t, request(handler, "GET", path+"/chapters", token, "", nil), 404)
	wantStatus(t, request(handler, "GET", path+"/progress", "", "", nil), 401)
	wantStatus(t, request(handler, "GET", path+"/progress", otherToken, "", nil), 404)
	wrongCursor := func(value string, status int) {
		t.Helper()
		req := httptest.NewRequest("GET", path+"/progress", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Last-Event-ID", value)
		reply := httptest.NewRecorder()
		handler.ServeHTTP(reply, req)
		wantStatus(t, reply, status)
	}
	wrongCursor("bad", 400)
	wrongCursor(version+":99", 400)
	wrongCursor(uuid.NewString()+":0", 409)
	server := httptest.NewServer(handler)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	resp, stream := openProgress(t, ctx, server.URL+path+"/progress", token, "")
	first := readProgressFrame(t, stream)
	if first.id != version+":1" || first.event != "progress.ready" {
		t.Fatalf("unexpected initial progress frame: %+v", first)
	}
	resp.Body.Close()
	server.Close()

	// The client and its HTTP server are gone while the queue worker completes both stages.
	repo := tasks.NewRepository(testGORM(t, db))
	worker := tasks.NewWorker(repo, files, slog.New(slog.NewTextHandler(io.Discard, nil)), ingest.InspectSubtitle, nil)
	process := func(id string) {
		t.Helper()
		payload, _ := json.Marshal(loadDelivery(t, db, id))
		if err := worker.ProcessTask(t.Context(), asynq.NewTask(tasks.EventType, payload)); err != nil {
			t.Fatal(err)
		}
	}
	process(accepted.TaskIDs[0])
	prepared := readResponse[ingest.Video](t, request(handler, "GET", path, token, "", nil))
	chapterTask := prepared.Products["chapters"]
	if prepared.Products["transcript"].Status != "available" || chapterTask.Status != "queued" ||
		prepared.Products["qa_index"].Status != "not_selected" {
		t.Fatalf("unexpected independent states: %+v", prepared.Products)
	}
	process(chapterTask.TaskID)
	process(chapterTask.TaskID)
	server = httptest.NewServer(testHandler(t, db, io.Discard, files))
	defer server.Close()
	resp, stream = openProgress(t, ctx, server.URL+path+"/progress", token, first.id)
	defer resp.Body.Close()
	if ready := readProgressFrame(t, stream); ready.event != "progress.ready" || ready.id != "" {
		t.Fatalf("replay ready frame would skip the unseen cursor: %+v", ready)
	}
	for i, expected := range []string{"running", "succeeded", "queued", "running", "succeeded"} {
		frame := readProgressFrame(t, stream)
		var task tasks.Task
		if err := json.Unmarshal([]byte(frame.data), &task); err != nil || task.Status != expected ||
			frame.event != "task.changed" || frame.id != fmt.Sprintf("%s:%d", version, i+2) {
			t.Fatalf("unexpected replay event: %+v decoded=%+v err=%v", frame, task, err)
		}
	}
	wantStatus(t, request(handler, "GET", path+"/chapters", otherToken, "", nil), 404)
	outlineReply := request(handler, "GET", path+"/chapters", token, "", nil)
	wantStatus(t, outlineReply, 200)
	outline := readResponse[tasks.ChapterOutline](t, outlineReply)
	transcript := readResponse[ingest.TranscriptPage](t, request(handler, "GET", path+"/transcript?q=预习", token, "", nil))
	if outline.VersionID != version || outline.Generator != tasks.ChapterGenerator || len(outline.Items) != 2 ||
		len(transcript.Items) != 1 || outline.Items[0].StartMS != 1250 || outline.Items[0].EndMS != 3000 ||
		outline.Items[0].KeyPoints[0].SegmentID != transcript.Items[0].ID {
		t.Fatalf("chapters do not match source evidence: %+v %+v", outline, transcript)
	}
	final := readResponse[ingest.Video](t, request(handler, "GET", path, token, "", nil))
	if final.Products["chapters"].Status != "available" || final.Products["playback"].Status != "unavailable" {
		t.Fatalf("snapshot did not recover latest product state: %+v", final.Products)
	}
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM video_chapter_outlines")
	newVersion := uuid.NewString()
	dbExec(t, db, `INSERT INTO video_versions (id, video_id, revision, content_sha256, processing_config)
		VALUES (?, ?, 2, REPEAT('b', 64), '{}')`, newVersion, accepted.ID)
	dbExec(t, db, "UPDATE videos SET active_version_id = ? WHERE id = ?", newVersion, accepted.ID)
	if reset := readProgressFrame(t, stream); reset.id != "" || reset.event != "progress.reset" {
		t.Fatalf("open stream did not reset when the version changed: %+v", reset)
	}
	wrongCursor(version+":6", 409)
	wantStatus(t, request(handler, "GET", path+"/chapters", token, "", nil), 404)
}

func TestVideoWorkspaceMigrationQueuesChaptersForExistingSelections(t *testing.T) {
	db := testDatabase(t)
	applyMigrationFixtures(t, db, "", "000006_model_usage.up.sql")
	owner := uuid.NewString()
	dbExec(t, db, "INSERT INTO users (id, account, password_hash) VALUES (?, 'chapter-migration', 'fixture')", owner)
	create := func(config string) string {
		t.Helper()
		video, version := uuid.NewString(), uuid.NewString()
		dbExec(t, db, `INSERT INTO videos (id, owner_id, title, source_kind, original_object_key)
			VALUES (?, ?, 'Legacy fixture', 'subtitle', 'fixture.srt')`, video, owner)
		dbExec(t, db, `INSERT INTO video_versions (id, video_id, revision, content_sha256, processing_config)
			VALUES (?, ?, 1, REPEAT('a', 64), ?)`, version, video, config)
		dbExec(t, db, `INSERT INTO segments (id, version_id, modality, ordinal, start_ms, end_ms, content)
			VALUES (?, ?, 'transcript', 0, 100, 200, 'Legacy transcript')`, uuid.NewString(), version)
		return version
	}
	planned := create(`{"processing_plan":{"revision":1,"stages":[{"stage":"chapters"}]}}`)
	added := create("{}")
	deselected := create(`{"processing_options":["qa_index"]}`)
	dbExec(t, db, "INSERT INTO version_processing_options VALUES (?, 'illustrated_note')", added)
	if err := migrations.Apply(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{planned, added} {
		assertSQLCount(t, db, 1, `SELECT COUNT(*) FROM processing_tasks t JOIN outbox_events o
			ON o.id = t.dispatch_id AND o.aggregate_id = t.id
			WHERE t.version_id = ? AND t.stage = 'chapters' AND t.status = 'queued' AND o.status = 'pending'`, version)
	}
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM processing_tasks WHERE version_id = ?", deselected)
}

func applyMigrationFixtures(t *testing.T, db *sql.DB, after, through string) {
	t.Helper()
	const directory = "../../migrations/"
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	dbExec(t, db, "CREATE TABLE IF NOT EXISTS schema_migrations (name VARCHAR(191) PRIMARY KEY, checksum CHAR(64), dirty BOOLEAN)")
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".up.sql") || name <= after || name > through {
			continue
		}
		source, err := os.ReadFile(directory + name)
		if err != nil {
			t.Fatal(err)
		}
		source = []byte(strings.ReplaceAll(string(source), "\r\n", "\n"))
		dbExec(t, db, string(source))
		dbExec(t, db, "INSERT INTO schema_migrations VALUES (?, ?, FALSE)", name, fmt.Sprintf("%x", sha256.Sum256(source)))
	}
}

type progressFrame struct{ id, event, data string }

func openProgress(t *testing.T, ctx context.Context, url, token, last string) (*http.Response, *bufio.Reader) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Last-Event-ID", last)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		resp.Body.Close()
		t.Fatalf("unexpected SSE response: %s %v", resp.Status, resp.Header)
	}
	return resp, bufio.NewReader(resp.Body)
}

func readProgressFrame(t *testing.T, stream *bufio.Reader) progressFrame {
	t.Helper()
	var frame progressFrame
	for {
		line, err := stream.ReadString('\n')
		if err != nil {
			t.Fatalf("read SSE frame: %v", err)
		}
		line = strings.TrimSuffix(line, "\n")
		key, value, _ := strings.Cut(line, ": ")
		switch key {
		case "id":
			frame.id = value
		case "event":
			frame.event = value
		case "data":
			frame.data = value
		case "":
			if frame.event != "" {
				return frame
			}
		}
	}
}
