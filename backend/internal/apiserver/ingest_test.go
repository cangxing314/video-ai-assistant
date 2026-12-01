package apiserver

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/hibiken/asynq"

	"videoassistant/backend/internal/collections"
	"videoassistant/backend/internal/ingest"
	"videoassistant/backend/internal/storage"
	"videoassistant/backend/internal/tasks"
	"videoassistant/backend/migrations"
)

const (
	subrip = "application/x-subrip"
	srtA   = "1\n00:00:00,000 --> 00:00:02,000\nText A\n"
	srtB   = "1\n00:00:00,000 --> 00:00:02,000\nText B\n"
)

func TestBatchConfirmationKeepsOrderAndIsolatesFailures(t *testing.T) {
	db, files, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "uploads-a", "password": "fixture password a"})
	_, other := registerAndLogin(t, handler, map[string]string{"account": "uploads-b", "password": "fixture password b"})
	collection := readResponse[collections.Collection](t, request(handler, "POST", collectionsURL, token, "collection",
		map[string]string{"title": "Batch example"}))
	createURL := collectionsURL + "/" + collection.ID + "/import-batches"
	a := declareUpload(t, handler, token, "authorize-a", subrip, []byte(srtA))
	b := declareUpload(t, handler, token, "authorize-b", subrip, []byte(srtB))
	invalid := declareUpload(t, handler, token, "authorize-invalid", subrip, []byte("wrong media"))
	if replay := declareUpload(t, handler, token, "authorize-a", subrip, []byte(srtA)); replay.ID != a.ID || replay.URL != a.URL {
		t.Fatal("upload authorization was not replayed")
	}
	post := func(ids ...string) map[string]any {
		items := make([]ingest.Selection, 0, len(ids))
		for _, id := range ids {
			items = append(items, ingest.Selection{
				UploadID: id, SourceKind: "subtitle", Title: "Subtitle", ProcessingOptions: []string{"qa_index"},
			})
		}
		return map[string]any{"items": items}
	}
	wantStatus(t, request(handler, "POST", createURL, token, "duplicate-upload", post(a.ID, a.ID)), 409)
	reply := request(handler, "POST", createURL, token, "register", post(a.ID, b.ID, invalid.ID))
	wantStatus(t, reply, 201)
	batch := readResponse[ingest.Batch](t, reply)
	if len(batch.Items) != 3 || batch.Counts["awaiting_upload"] != 3 {
		t.Fatalf("invalid initial batch: %+v", batch)
	}
	replayBatch := request(handler, "POST", createURL, token, "register", post(a.ID, b.ID, invalid.ID))
	wantStatus(t, replayBatch, 201)
	if replay := readResponse[ingest.Batch](t, replayBatch); replay.ID != batch.ID || replay.Items[0].ID != batch.Items[0].ID {
		t.Fatal("repeating batch registration created new resources")
	}
	wantStatus(t, request(handler, "POST", createURL, token, "another-batch", post(a.ID)), 409)
	base := "/api/v1/import-batches/" + batch.ID
	wantStatus(t, request(handler, "GET", base, other, "", nil), 404)
	wantStatus(t, request(handler, "POST", base+"/confirm", other, "no-access", nil), 404)
	batchBefore := request(handler, "POST", base+"/confirm", token, "pending", nil)
	wantStatus(t, batchBefore, 202)
	states := readResponse[ingest.Batch](t, batchBefore)
	if states.Counts["awaiting_upload"] != 3 || states.Items[0].ErrorCode == nil || *states.Items[0].ErrorCode != "UPLOAD_INCOMPLETE" {
		t.Fatalf("incomplete upload was not reported: %+v", states)
	}

	wantStatus(t, putUpload(t, handler, b, []byte(srtB)), 204)
	wantStatus(t, putUpload(t, handler, invalid, []byte("wrong media")), 204)
	pendingReplay := request(handler, "POST", base+"/confirm", token, "pending", nil)
	wantStatus(t, pendingReplay, 202)
	if replay := readResponse[ingest.Batch](t, pendingReplay); replay.Counts["awaiting_upload"] != 3 {
		t.Fatal("replaying an incomplete check should not accept a later upload")
	}
	reply = request(handler, "POST", base+"/confirm", token, "accepted", nil)
	wantStatus(t, reply, 202)
	confirmed := readResponse[ingest.Batch](t, reply)
	if confirmed.Counts["queued"] != 1 || confirmed.Counts["failed"] != 1 || confirmed.Counts["awaiting_upload"] != 1 ||
		confirmed.Items[1].VideoID == nil || len(confirmed.Items[1].TaskIDs) != 1 ||
		confirmed.Items[2].ErrorCode == nil || *confirmed.Items[2].ErrorCode != "INVALID_MEDIA" {
		t.Fatalf("mixed batch state: %+v", confirmed)
	}
	wantStatus(t, putUpload(t, handler, a, []byte(srtA)), 204)
	itemURL := base + "/items/" + batch.Items[0].ID + "/confirm"
	responses := make(chan *httptest.ResponseRecorder, 3)
	for attempt := range 3 {
		go func() {
			responses <- request(handler, "POST", itemURL, token, fmt.Sprint("confirm-", attempt), nil)
		}()
	}
	var first ingest.Item
	for range 3 {
		reply := <-responses
		wantStatus(t, reply, 202)
		item := readResponse[ingest.Item](t, reply)
		if item.VideoID == nil || item.VersionID == nil || len(item.TaskIDs) != 1 || item.Status != "queued" {
			t.Fatalf("invalid confirmed item: %+v", item)
		}
		if first.VideoID == nil {
			first = item
		}
		if *item.VideoID != *first.VideoID || *item.VersionID != *first.VersionID || item.TaskIDs[0] != first.TaskIDs[0] {
			t.Fatal("concurrent confirmations created different resources")
		}
	}
	assertMembers(t, handler, token, collectionsURL+"/"+collection.ID, []collections.Member{
		{VideoID: *first.VideoID, Position: 1}, {VideoID: *confirmed.Items[1].VideoID, Position: 2},
	})
	wantStatus(t, request(handler, "GET", "/api/v1/videos/"+*first.VideoID, other, "", nil), 404)
	videoReply := request(handler, "GET", "/api/v1/videos/"+*first.VideoID, token, "", nil)
	wantStatus(t, videoReply, 200)
	video := readResponse[ingest.Video](t, videoReply)
	if video.Status != "queued" || video.ActiveVersionID != nil {
		t.Fatal("confirmed source must be queued until a version is published")
	}
	if want := tasks.PlanIngest([]string{"qa_index"}); !reflect.DeepEqual(video.ProcessingPlan, &want) {
		t.Fatalf("batch item processing plan = %+v, want %+v", video.ProcessingPlan, want)
	}
	wantStatus(t, putUpload(t, handler, a, []byte(srtA)), 204)
	reply = putUpload(t, handler, a, []byte(srtB))
	wantStatus(t, reply, 400)
	wantCode(t, reply, "UPLOAD_DIGEST_MISMATCH")
	var source, digest string
	if err := db.QueryRow(`SELECT u.source_object_key, v.content_sha256 FROM video_version_sources s
		JOIN upload_intents u ON u.id = s.upload_id JOIN video_versions v ON v.id = s.version_id
		WHERE s.owner_id = ? AND s.version_id = ?`, owner.ID, *first.VersionID).Scan(&source, &digest); err != nil {
		t.Fatal(err)
	}
	file, err := files.OpenSource(source)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	body, err := io.ReadAll(file)
	if err != nil || string(body) != srtA || digest != fmt.Sprintf("%x", sha256.Sum256([]byte(srtA))) {
		t.Fatalf("source differs from confirmed bytes: %v", err)
	}
	assertSQLCount(t, db, 2, "SELECT COUNT(*) FROM videos")
	assertSQLCount(t, db, 2, "SELECT COUNT(*) FROM processing_tasks")
	assertSQLCount(t, db, 2, "SELECT COUNT(*) FROM outbox_events WHERE status = 'pending' AND event_type = 'ingest.requested'")
}

func TestVideoConfirmationStoresProcessingPlan(t *testing.T) {
	db, _, handler := ingestFixture(t)
	_, token := registerAndLogin(t, handler, map[string]string{"account": "plan-owner", "password": "fixture password"})
	upload := declareUpload(t, handler, token, "authorize-plan", subrip, []byte(srtA))
	wantStatus(t, putUpload(t, handler, upload, []byte(srtA)), 204)
	selection := ingest.Selection{UploadID: upload.ID, Title: "Summary only", SourceKind: "subtitle", ProcessingOptions: []string{"summary"}}
	reply := request(handler, "POST", "/api/v1/videos", token, "confirm-plan", selection)
	wantStatus(t, reply, 202)
	video := readResponse[ingest.Video](t, reply)
	want := tasks.PlanIngest(selection.ProcessingOptions)
	if !reflect.DeepEqual(video.ProcessingPlan, &want) || video.Transcript == nil {
		t.Fatalf("unexpected confirmation %+v", video)
	}
	versionID := video.Transcript.VersionID
	var config []byte
	if err := db.QueryRow("SELECT processing_config FROM video_versions WHERE id = ?", versionID).Scan(&config); err != nil {
		t.Fatal(err)
	}
	var stored struct {
		Plan *tasks.ProcessingPlan `json:"processing_plan"`
	}
	if err := json.Unmarshal(config, &stored); err != nil || !reflect.DeepEqual(stored.Plan, &want) {
		t.Fatalf("unexpected stored processing plan %s, %v", config, err)
	}

	// 模拟仅保存选项的早期版本。
	dbExec(t, db, "UPDATE video_versions SET processing_config = JSON_REMOVE(processing_config, '$.processing_plan') WHERE id = ?", versionID)
	reply = request(handler, "GET", "/api/v1/videos/"+video.ID, token, "", nil)
	wantStatus(t, reply, 200)
	if legacy := readResponse[ingest.Video](t, reply); !reflect.DeepEqual(legacy.ProcessingPlan, &want) {
		t.Fatalf("unexpected legacy processing plan %+v", legacy.ProcessingPlan)
	}
	reply = request(handler, "POST", "/api/v1/videos", token, "confirm-plan-replay", selection)
	wantStatus(t, reply, 202)
	if replay := readResponse[ingest.Video](t, reply); replay.ID != video.ID {
		t.Fatalf("confirmation recreated video %q", replay.ID)
	}
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM processing_tasks WHERE stage = 'ingest_prepare'")
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM processing_tasks")
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM outbox_events")
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM video_versions WHERE JSON_CONTAINS_PATH(processing_config, 'one', '$.processing_plan')")
}

func TestSingleConfirmationRollsBackWhenOutboxWriteFails(t *testing.T) {
	db, _, handler := ingestFixture(t)
	_, token := registerAndLogin(t, handler, map[string]string{"account": "single-upload", "password": "fixture password"})
	upload := declareUpload(t, handler, token, "authorize", subrip, []byte(srtA))
	tampered := upload
	tampered.URL = strings.Split(upload.URL, "?")[0] + "?signature=" + strings.Repeat("0", 64)
	wantStatus(t, putUpload(t, handler, tampered, []byte(srtA)), 404)
	selection := map[string]string{"upload_id": upload.ID, "title": "Single subtitle", "source_kind": "subtitle"}
	wantStatus(t, request(handler, "POST", "/api/v1/videos", token, "confirm", selection), 409)
	wantStatus(t, putUpload(t, handler, upload, []byte(srtA)), 204)
	dbExec(t, db, `CREATE TRIGGER fail_outbox BEFORE INSERT ON outbox_events FOR EACH ROW
		SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'test outbox failure'`)
	wantStatus(t, request(handler, "POST", "/api/v1/videos", token, "confirm", selection), 500)
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM videos")
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM video_versions")
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM processing_tasks")
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM upload_intents WHERE confirmed_video_id IS NOT NULL")
	dbExec(t, db, "DROP TRIGGER fail_outbox")
	reply := request(handler, "POST", "/api/v1/videos", token, "confirm", selection)
	wantStatus(t, reply, 202)
	original := readResponse[ingest.Video](t, reply)
	for _, key := range []string{"confirm", "different-key"} {
		replay := request(handler, "POST", "/api/v1/videos", token, key, selection)
		wantStatus(t, replay, 202)
		if readResponse[ingest.Video](t, replay).ID != original.ID {
			t.Fatal("direct confirmation duplicated the video")
		}
	}
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM outbox_events")
}

func TestVideoConfirmationReadsMP4Metadata(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg is needed to create the MP4 fixture")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe is needed to inspect the MP4 fixture")
	}
	db, files, handler := ingestFixture(t)
	_, token := registerAndLogin(t, handler, map[string]string{"account": "video-upload", "password": "fixture password"})
	worker := tasks.NewWorker(tasks.NewRepository(testGORM(t, db)), files, slog.New(slog.NewTextHandler(io.Discard, nil)),
		ingest.InspectSubtitle, ingest.NewEmbeddedSubtitleInspector("ffprobe", ffmpeg))
	type track struct {
		Index    int    `json:"index"`
		Codec    string `json:"codec"`
		Language string `json:"language"`
		Default  bool   `json:"default"`
	}
	for _, name := range []string{"video-only", "video-audio-and-subtitles", "legacy-video-audio-and-subtitles"} {
		withTracks := name != "video-only"
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			video := filepath.Join(dir, "tiny.mp4")
			args := []string{"-nostdin", "-v", "error", "-f", "lavfi", "-i", "color=black:s=32x32:d=0.2"}
			if withTracks {
				english, chinese := filepath.Join(dir, "english.srt"), filepath.Join(dir, "chinese.srt")
				for path, text := range map[string]string{english: "English", chinese: "中文字幕"} {
					if err := os.WriteFile(path, []byte("1\n00:00:00,050 --> 00:00:00,150\n"+text+"\n"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				args = append(args, "-f", "lavfi", "-i", "sine=frequency=440:duration=0.2", "-i", english, "-i", chinese,
					"-map", "0:v:0", "-map", "1:a:0", "-map", "2:s:0", "-map", "3:s:0", "-c:a", "aac", "-c:s", "mov_text",
					"-metadata:s:a:0", "language=eng", "-metadata:s:s:0", "language=eng", "-metadata:s:s:1", "language=zho",
					"-disposition:s:0", "0", "-disposition:s:1", "default")
			}
			command := exec.CommandContext(t.Context(), ffmpeg, append(args, "-c:v", "mpeg4", video)...)
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("create test video: %v, %s", err, output)
			}
			data, err := os.ReadFile(video)
			if err != nil {
				t.Fatal(err)
			}
			upload := declareUpload(t, handler, token, "authorize-"+name, "video/mp4", data)
			wantStatus(t, putUpload(t, handler, upload, data), 204)
			reply := request(handler, "POST", "/api/v1/videos", token, "confirm-"+name, map[string]string{
				"upload_id": upload.ID, "title": name, "source_kind": "video",
			})
			wantStatus(t, reply, 202)
			confirmed := readResponse[ingest.Video](t, reply)
			if len(confirmed.TaskIDs) != 1 {
				t.Fatalf("expected one prepare task, got %+v", confirmed)
			}
			taskID := confirmed.TaskIDs[0]
			var duration int64
			var key, digest string
			var metadata []byte
			err = db.QueryRow(`SELECT vv.duration_ms, a.object_key, a.sha256, a.metadata
				FROM video_versions vv JOIN artifacts a ON a.version_id = vv.id
				WHERE vv.video_id = ? AND a.kind = 'source_media' AND a.logical_key = 'original'`, confirmed.ID).
				Scan(&duration, &key, &digest, &metadata)
			if err != nil || duration != 200 || key != storage.SourceKey(upload.ID) || digest != fmt.Sprintf("%x", sha256.Sum256(data)) {
				t.Fatalf("unexpected source metadata duration=%d key=%q digest=%q err=%v", duration, key, digest, err)
			}
			var tracks struct {
				Audio    []track `json:"audio_tracks"`
				Subtitle []track `json:"subtitle_tracks"`
			}
			if err := json.Unmarshal(metadata, &tracks); err != nil {
				t.Fatal(err)
			}
			if name == "legacy-video-audio-and-subtitles" {
				dbExec(t, db, `DELETE a FROM artifacts a JOIN processing_tasks t ON a.version_id = t.version_id
					WHERE t.id = ? AND a.kind = 'source_media'`, taskID)
			}
			payload, err := json.Marshal(loadDelivery(t, db, taskID))
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := worker.ProcessTask(t.Context(), asynq.NewTask(tasks.EventType, payload)); err != nil {
					t.Fatal(err)
				}
			}
			wantTaskStatus(t, handler, "/api/v1/tasks/"+taskID, token, "succeeded")
			if !withTracks {
				if tracks.Audio == nil || tracks.Subtitle == nil || len(tracks.Audio) != 0 || len(tracks.Subtitle) != 0 {
					t.Fatalf("expected two empty track lists, got %s", metadata)
				}
				assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM segments")
				return
			}
			if len(tracks.Audio) != 1 || tracks.Audio[0].Index != 1 || tracks.Audio[0].Codec != "aac" || tracks.Audio[0].Language != "eng" {
				t.Fatalf("unexpected audio tracks: %s", metadata)
			}
			defaultTrack := track{Index: 3, Codec: "mov_text", Language: "zho", Default: true}
			englishTrack := track{Index: 2, Codec: "mov_text", Language: "eng"}
			if len(tracks.Subtitle) != 2 || tracks.Subtitle[0] != englishTrack || tracks.Subtitle[1] != defaultTrack {
				t.Fatalf("unexpected subtitle tracks: %s", metadata)
			}
			var cue tasks.SubtitleCue
			var sourceMetadata []byte
			err = db.QueryRow(`SELECT s.start_ms, s.end_ms, s.content, a.metadata
				FROM segments s JOIN processing_tasks t ON t.version_id = s.version_id
				JOIN artifacts a ON a.id = s.artifact_id AND a.version_id = s.version_id
				WHERE t.id = ? AND s.modality = 'transcript' AND a.kind = 'source_verified'`, taskID).
				Scan(&cue.StartMS, &cue.EndMS, &cue.Text, &sourceMetadata)
			if err != nil || cue != (tasks.SubtitleCue{StartMS: 50, EndMS: 150, Text: "中文字幕"}) {
				t.Fatalf("unexpected subtitle segment: %+v, %v", cue, err)
			}
			var source struct {
				EmbeddedSubtitle track `json:"embedded_subtitle"`
			}
			if err := json.Unmarshal(sourceMetadata, &source); err != nil || source.EmbeddedSubtitle != defaultTrack {
				t.Fatalf("unexpected subtitle provenance: %s, %v", sourceMetadata, err)
			}
			var count int
			if err := db.QueryRow(`SELECT COUNT(*) FROM segments s JOIN processing_tasks t ON t.version_id = s.version_id WHERE t.id = ?`, taskID).
				Scan(&count); err != nil || count != 1 {
				t.Fatalf("expected one subtitle segment after duplicate delivery, got %d, %v", count, err)
			}
		})
	}
}

func ingestFixture(t *testing.T) (*sql.DB, *storage.Local, http.Handler) {
	t.Helper()
	db := testDatabase(t)
	if err := migrations.Apply(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	files, err := storage.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return db, files, testHandler(t, db, io.Discard, files)
}

func declareUpload(t *testing.T, handler http.Handler, token, key, mediaType string, data []byte) ingest.Upload {
	t.Helper()
	reply := request(handler, "POST", "/api/v1/uploads", token, key, ingest.UploadRequest{
		Filename: "fixture", ContentType: mediaType, SizeBytes: int64(len(data)), SHA256: fmt.Sprintf("%x", sha256.Sum256(data)),
	})
	wantStatus(t, reply, 201)
	result := readResponse[ingest.Upload](t, reply)
	if _, err := uuid.Parse(result.ID); err != nil || result.URL == "" || result.Headers["Content-Type"] != mediaType {
		t.Fatal("invalid upload authorization")
	}
	return result
}

func putUpload(t *testing.T, handler http.Handler, upload ingest.Upload, data []byte) *httptest.ResponseRecorder {
	t.Helper()
	target, err := url.Parse(upload.URL)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("PUT", target.RequestURI(), bytes.NewReader(data))
	req.Header.Set("Content-Type", upload.Headers["Content-Type"])
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	return recorder
}

func assertSQLCount(t *testing.T, db *sql.DB, expected int, query string, args ...any) {
	t.Helper()
	var count int
	if err := db.QueryRow(query, args...).Scan(&count); err != nil || count != expected {
		t.Fatalf("count = %d, want %d: %v", count, expected, err)
	}
}
