package apiserver

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/hibiken/asynq"

	"videoassistant/backend/internal/frames"
	"videoassistant/backend/internal/ingest"
	"videoassistant/backend/internal/tasks"
)

func TestChapterFrameWorkerUsesOriginalRangesAndReusesManualFrame(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg is required for chapter frame fixtures")
	}
	db, files, handler := ingestFixture(t)
	_, token := registerAndLogin(t, handler, map[string]string{"account": "chapter-frame-owner", "password": "test password"})
	_, other := registerAndLogin(t, handler, map[string]string{"account": "chapter-frame-other", "password": "test password"})
	dir := t.TempDir()
	caption := filepath.Join(dir, "caption.srt")
	file := filepath.Join(dir, "chapter-frames.mp4")
	if err := os.WriteFile(caption, []byte("1\n00:00:00,500 --> 00:00:01,500\nOpening\n\n2\n00:00:22,000 --> 00:00:23,500\nConclusion\n"), 0600); err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(t.Context(), ffmpeg, "-nostdin", "-v", "error", "-f", "lavfi", "-i",
		"color=black:s=160x90:r=4:d=24", "-i", caption, "-map", "0:v:0", "-map", "1:s:0",
		"-vf", "drawbox=x=0:y=0:w=iw:h=ih:color=white:t=fill:enable='gte(t,21)'",
		"-threads", "2", "-c:v", "libx264", "-c:s", "mov_text", file)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generate chapter video: %v %s", err, output)
	}
	content, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	upload := declareUpload(t, handler, token, "chapter-visual-upload", "video/mp4", content)
	wantStatus(t, putUpload(t, handler, upload, content), 204)
	submit := request(handler, "POST", "/api/v1/videos", token, "chapter-visual-confirm",
		ingest.Selection{UploadID: upload.ID, Title: "Chapter visual fixture", SourceKind: "video", ProcessingOptions: []string{"illustrated_note"}})
	wantStatus(t, submit, 202)
	video := readResponse[ingest.Video](t, submit)
	version, path := video.Transcript.VersionID, "/api/v1/videos/"+video.ID
	manual := request(handler, "POST", path+"/frames", token, "", map[string]any{"version_id": version, "at_ms": 1000})
	wantStatus(t, manual, 200)
	frame := readResponse[frames.Frame](t, manual)
	repo := tasks.NewRepository(testGORM(t, db))
	worker := tasks.NewWorker(repo, files, slog.New(slog.NewTextHandler(io.Discard, nil)), ingest.InspectSubtitle,
		ingest.NewEmbeddedSubtitleInspector("ffprobe", ffmpeg)).WithFrameExtractor(frames.NewExtractor(ffmpeg))
	process := func(id string) {
		t.Helper()
		message, err := json.Marshal(loadDelivery(t, db, id))
		if err != nil {
			t.Fatal(err)
		}
		if err := worker.ProcessTask(t.Context(), asynq.NewTask(tasks.EventType, message)); err != nil {
			t.Fatal(err)
		}
	}
	detail := func() ingest.Video {
		t.Helper()
		result := request(handler, "GET", path, token, "", nil)
		wantStatus(t, result, 200)
		return readResponse[ingest.Video](t, result)
	}
	process(video.TaskIDs[0])
	state := detail().Products
	if state["chapters"].Status != "queued" || state["visual_evidence"].Status != "waiting" {
		t.Fatalf("selection started before chapters: %+v", state)
	}
	process(state["chapters"].TaskID)
	selectionTask := detail().Products["visual_evidence"]
	if selectionTask.Status != "queued" {
		t.Fatalf("chapter completion did not queue visual evidence: %+v", selectionTask)
	}
	wantStatus(t, request(handler, "GET", path+"/chapter-frames", token, "", nil), 404)
	process(selectionTask.TaskID)
	process(selectionTask.TaskID)
	if state := detail().Products["visual_evidence"]; state.Status != "available" {
		t.Fatalf("visual evidence was not published: %+v", state)
	}
	result := request(handler, "GET", path+"/chapter-frames", token, "", nil)
	wantStatus(t, result, 200)
	selected := readResponse[frames.ChapterSelections](t, result)
	if len(selected.Items) != 2 || selected.VersionID != version || selected.Items[0].Frame == nil ||
		*selected.Items[0].Frame != frame || selected.Items[1].Frame == nil {
		t.Fatalf("original manual frame was not reused: %+v", selected)
	}
	outline := readResponse[tasks.ChapterOutline](t, request(handler, "GET", path+"/chapters", token, "", nil))
	for i, item := range selected.Items {
		chapter := outline.Items[i]
		if item.ChapterID != chapter.ID || item.Frame.TimestampUS < chapter.StartMS*1000 ||
			item.Frame.TimestampUS >= chapter.EndMS*1000 {
			t.Fatalf("frame escaped its chapter: %+v %+v", item, chapter)
		}
		wantStatus(t, request(handler, "GET", path+"/frames/"+item.Frame.ID+"/image", token, "", nil), 200)
	}
	wantStatus(t, request(handler, "GET", path+"/chapter-frames", other, "", nil), 404)
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM video_chapter_selections")
	assertSQLCount(t, db, 2, "SELECT COUNT(*) FROM video_frames")
}
