package apiserver

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/hibiken/asynq"

	"videoassistant/backend/internal/frames"
	"videoassistant/backend/internal/ingest"
	"videoassistant/backend/internal/tasks"
	"videoassistant/backend/migrations"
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
	noteTask := detail().Products["illustrated_note"]
	if noteTask.Status != "queued" {
		t.Fatalf("selection did not enqueue the illustrated note: %+v", noteTask)
	}
	notePath := path + "/illustrated-note"
	wantStatus(t, request(handler, "GET", notePath, token, "", nil), 404)
	process(noteTask.TaskID)
	process(noteTask.TaskID)
	noteResult := request(handler, "GET", notePath, token, "", nil)
	wantStatus(t, noteResult, 200)
	note := readResponse[tasks.NoteDocument](t, noteResult)
	if note.VersionID != version || note.Generator != tasks.NoteGenerator || note.Revision != 1 ||
		len(note.Chapters) != 2 || detail().Products["illustrated_note"].Status != "available" {
		t.Fatalf("illustrated note was not published: %+v", note)
	}
	for i, chapter := range note.Chapters {
		if chapter.ID != outline.Items[i].ID || len(chapter.Blocks) != 2 {
			t.Fatalf("chapter did not preserve its evidence: %+v", chapter)
		}
		excerpt, image := chapter.Blocks[0], chapter.Blocks[1]
		if excerpt.Kind != "excerpt" || excerpt.Evidence.ID != outline.Items[i].KeyPoints[0].SegmentID ||
			excerpt.Text != outline.Items[i].KeyPoints[0].Text || excerpt.Evidence.StartMS == nil ||
			image.Kind != "image" || image.Evidence.TimestampUS == nil || image.Evidence.ID != selected.Items[i].Frame.ID ||
			*image.Evidence.TimestampUS != selected.Items[i].Frame.TimestampUS {
			t.Fatalf("note blocks refer to the wrong evidence: %+v", chapter.Blocks)
		}
	}
	wantStatus(t, request(handler, "GET", notePath, other, "", nil), 404)
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM video_illustrated_notes")
}

func TestVisualMigrationsBackfillExistingChaptersAndSelectedFrames(t *testing.T) {
	db := testDatabase(t)
	applyMigrationFixtures(t, db, "", "000008_video_frames.up.sql")
	owner, video, version, upload := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	dbExec(t, db, "INSERT INTO users (id, account, password_hash) VALUES (?, 'visual-migration', 'fixture')", owner)
	dbExec(t, db, `INSERT INTO videos (id, owner_id, title, source_kind, original_object_key)
		VALUES (?, ?, 'Legacy', 'video', 'sources/fixture')`, video, owner)
	dbExec(t, db, `INSERT INTO video_versions (id, video_id, revision, duration_ms, content_sha256, processing_config)
		VALUES (?, ?, 1, 10000, REPEAT('a', 64), '{"processing_plan":{"stages":[{"stage":"collect_visual_evidence"}]}}')`, version, video)
	dbExec(t, db, `INSERT INTO upload_intents
		(id, owner_id, staging_object_key, content_type, size_bytes, content_sha256, expires_at, confirmed_video_id, source_object_key)
		VALUES (?, ?, 'staging/fixture', 'video/mp4', 20, UNHEX(REPEAT('a', 64)), UTC_TIMESTAMP(6), ?, 'sources/fixture')`,
		upload, owner, video)
	dbExec(t, db, "INSERT INTO video_version_sources (version_id, video_id, owner_id, upload_id) VALUES (?, ?, ?, ?)",
		version, video, owner, upload)
	dbExec(t, db, "INSERT INTO video_chapter_outlines VALUES (?, 'fixture', JSON_ARRAY())", version)
	applyMigrationFixtures(t, db, "000008_video_frames.up.sql", "000009_chapter_frames.up.sql")
	assertTask := func(stage string) {
		t.Helper()
		assertSQLCount(t, db, 1, `SELECT COUNT(*) FROM processing_tasks t JOIN outbox_events o
			ON o.id = t.dispatch_id AND o.aggregate_id = t.id
			WHERE t.version_id = ? AND t.stage = ? AND t.status = 'queued' AND o.status = 'pending'`, version, stage)
	}
	assertTask(tasks.StageVisualEvidence)
	dbExec(t, db, "INSERT INTO video_chapter_selections VALUES (?, 'fixture', JSON_ARRAY())", version)
	for range 2 {
		if err := migrations.Apply(t.Context(), db); err != nil {
			t.Fatal(err)
		}
		assertTask(tasks.StageIllustratedNote)
	}
}
