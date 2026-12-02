package apiserver

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"videoassistant/backend/internal/cleanup"
	"videoassistant/backend/internal/collections"
	"videoassistant/backend/internal/indexing"
	"videoassistant/backend/internal/ingest"
	"videoassistant/backend/internal/storage"
	"videoassistant/backend/internal/tasks"
)

func TestVideoDeletionRetriesCleanupAndFencesLateWriters(t *testing.T) {
	db, files, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "cleanup-owner", "password": "fixture password"})
	other, outsider := registerAndLogin(t, handler, map[string]string{"account": "cleanup-other", "password": "fixture password"})
	upload := declareUpload(t, handler, token, "authorize", subrip, []byte(srtA))
	wantStatus(t, putUpload(t, handler, upload, []byte(srtA)), 204)
	confirmed := request(handler, "POST", "/api/v1/videos", token, "confirm", ingest.Selection{
		UploadID: upload.ID, SourceKind: "subtitle", Title: "Cleanup fixture",
	})
	wantStatus(t, confirmed, 202)
	video := readResponse[ingest.Video](t, confirmed)
	collected := request(handler, "POST", collectionsURL, token, "cleanup-collection", map[string]string{"title": "Cleanup collection"})
	wantStatus(t, collected, 201)
	collection := readResponse[collections.Collection](t, collected)
	collectionPath := collectionsURL + "/" + collection.ID
	wantStatus(t, request(handler, "PUT", collectionPath+"/items/"+video.ID, token, "", nil), 200)
	memberRevision := collection.Revision + 1
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM collections WHERE id = ? AND revision = ?", collection.ID, memberRevision)
	delivery := loadDelivery(t, db, video.TaskIDs[0])
	dbx := testGORM(t, db)
	repo := tasks.NewRepository(dbx)
	attempt := claim(t, repo, delivery)
	otherVideo := addVideo(t, db, other.ID)
	shared := seedConversationSource(t, db, files, otherVideo, 1, "Other account keeps this frame.", 65)
	uniqueJPEG := append(bytes.Clone(shared.jpeg), 0)
	unique := fmt.Sprintf("%x", sha256.Sum256(uniqueJPEG))
	if err := files.StoreFrame(t.Context(), unique, uniqueJPEG); err != nil {
		t.Fatal(err)
	}
	for i, digest := range []string{shared.digest, unique} {
		dbExec(t, db, `INSERT INTO video_frames (id, version_id, timestamp_us, sha256, width, height)
			VALUES (?, ?, ?, ?, 4, 2)`, uuid.NewString(), attempt.VersionID, i, digest)
	}
	original, err := files.OpenSource(storage.SourceKey(upload.ID))
	if err != nil {
		t.Fatal(err)
	}
	sourcePath := original.Name()
	if err := original.Close(); err != nil {
		t.Fatal(err)
	}
	stagingPath := filepath.Join(filepath.Dir(filepath.Dir(sourcePath)), "staging", upload.ID)

	legacy, foreign := "ffffffff-ffff-4fff-bfff-ffffffffffff", uuid.NewString()
	dbExec(t, db, `INSERT INTO index_builds
		(id, version_id, modality, execution_epoch, config_sha256, config, collection_name, manifest, status, expected_count)
		VALUES (?, ?, 'transcript', 0, REPEAT('a', 64), '{}', 'transcript_synthetic_v1', '{}', 'verified', 1)`, legacy, attempt.VersionID)
	dbExec(t, db, "INSERT INTO index_publications (version_id, modality, build_id) VALUES (?, 'transcript', ?)", attempt.VersionID, legacy)
	dbExec(t, db, `INSERT INTO index_builds
		(id, version_id, modality, execution_epoch, config_sha256, config, collection_name, manifest, status, expected_count)
		VALUES (?, ?, 'transcript', 0, REPEAT('a', 64), '{}', 'transcript_synthetic_v1', '{}', 'verified', 1)`, foreign, shared.version)
	filterFor := func(id string) string {
		return fmt.Sprintf("index_build_id == %q and owner_id == %q and version_id == %q and modality == %q",
			id, owner.ID, attempt.VersionID, "transcript")
	}
	inserting, release := make(chan string, 1), make(chan struct{})
	releaseWrite := sync.OnceFunc(func() { close(release) })
	var vectorFailure atomic.Bool
	vectorFailure.Store(true)
	var mu sync.Mutex
	vectors := map[string]bool{legacy: true, foreign: true}
	var deleteCalls int
	milvus := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/v2/vectordb/collections/create", "/v2/vectordb/collections/load":
			_, _ = io.WriteString(w, `{"code":0}`)
		case "/v2/vectordb/collections/has":
			_, _ = io.WriteString(w, `{"code":0,"data":{"has":true}}`)
		case "/v2/vectordb/collections/get_load_state":
			_, _ = io.WriteString(w, `{"code":0,"data":{"loadState":"LoadStateLoaded"}}`)
		case "/v2/vectordb/entities/insert":
			var input struct {
				Data []struct {
					Build string `json:"index_build_id"`
				}
			}
			if err := json.NewDecoder(req.Body).Decode(&input); err != nil || len(input.Data) != 1 {
				http.Error(w, "invalid insert", 400)
				return
			}
			id := input.Data[0].Build
			inserting <- id
			<-release
			mu.Lock()
			vectors[id] = true
			mu.Unlock()
			http.Error(w, "injected response lost after insert", 503)
		case "/v2/vectordb/entities/delete":
			var input struct{ Filter, CollectionName string }
			if err := json.NewDecoder(req.Body).Decode(&input); err != nil || input.CollectionName != "transcript_synthetic_v1" {
				http.Error(w, "invalid delete", 400)
				return
			}
			mu.Lock()
			defer mu.Unlock()
			deleteCalls++
			if vectorFailure.Swap(false) {
				http.Error(w, "injected Milvus outage", 503)
				return
			}
			for id := range vectors {
				if id != foreign && input.Filter == filterFor(id) {
					delete(vectors, id)
					_, _ = io.WriteString(w, `{"code":0}`)
					return
				}
			}
			t.Errorf("unexpected or repeated build filter %q", input.Filter)
			http.Error(w, "invalid filter", 400)
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(milvus.Close)
	t.Cleanup(releaseWrite)
	input := indexing.TranscriptInput{OwnerID: owner.ID, VersionID: attempt.VersionID,
		Modality: "transcript", Embedder: "synthetic-sha256-v1", Dimension: 4, Metric: "COSINE",
		Segments: []indexing.SegmentVector{{SegmentID: uuid.NewString(), Vector: [4]float32{1, 0, 0, 0}}},
	}
	wrote := make(chan error, 1)
	go func() {
		_, err := indexing.WriteTranscriptTestBuild(t.Context(), db, milvus.URL, input)
		wrote <- err
	}()
	var build string
	select {
	case build = <-inserting:
	case err := <-wrote:
		t.Fatalf("writer never reached Milvus: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("writer did not start")
	}
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM index_vector_writes WHERE build_id = ? AND write_until > UTC_TIMESTAMP(6)", build)

	path := "/api/v1/videos/" + video.ID
	wantStatus(t, request(handler, "DELETE", path, outsider, "", nil), 404)
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM video_cleanup_jobs")
	dbExec(t, db, `CREATE TRIGGER fail_cleanup_job BEFORE INSERT ON video_cleanup_jobs FOR EACH ROW
		SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'injected cleanup job failure'`)
	wantStatus(t, request(handler, "DELETE", path, token, "", nil), 500)
	wantStatus(t, request(handler, "GET", path, token, "", nil), 200)
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM collections WHERE id = ? AND revision = ?", collection.ID, memberRevision)
	dbExec(t, db, "DROP TRIGGER fail_cleanup_job")
	deleted := request(handler, "DELETE", path, token, "", nil)
	wantStatus(t, deleted, 204)
	requestID := deleted.Header().Get("X-Request-ID")
	wantStatus(t, request(handler, "DELETE", path, token, "", nil), 204)
	wantStatus(t, request(handler, "GET", path, token, "", nil), 404)
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM collections WHERE id = ? AND revision = ?", collection.ID, memberRevision+1)
	assertMembers(t, handler, token, collectionPath, []collections.Member{})
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM video_cleanup_jobs WHERE video_id = ? AND request_id = ?", video.ID, requestID)
	if err := repo.Finish(t.Context(), *attempt, tasks.Outcome{
		SubtitleCues: []tasks.SubtitleCue{{StartMS: 0, EndMS: 1000, Text: "late result"}},
	}); err != nil {
		t.Fatal(err)
	}
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM segments WHERE version_id = ?", attempt.VersionID)
	if replay, err := repo.Claim(t.Context(), delivery, time.Minute); err != nil || replay != nil {
		t.Fatalf("old event produced a new attempt: %+v, %v", replay, err)
	}
	if _, err := indexing.WriteTranscriptTestBuild(t.Context(), db, milvus.URL, input); err != indexing.ErrNoTranscript {
		t.Fatalf("a deleted video accepted a new vector writer: %v", err)
	}

	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	logger.Info("video tombstone committed and late publication rejected", "request_id", requestID, "video_id", video.ID,
		"task_id", delivery.TaskID, "event_id", delivery.EventID, "attempt_id", attempt.ID)
	worker := cleanup.NewVideoWorker(dbx, files, milvus.URL, logger)
	run := func(status, code string, number int) {
		t.Helper()
		if worked, err := worker.RunNext(t.Context()); err != nil || !worked {
			t.Fatalf("cleanup attempt %d: worked=%v, err=%v", number, worked, err)
		}
		assertSQLCount(t, db, 1, `SELECT COUNT(*) FROM video_cleanup_jobs
			WHERE video_id = ? AND status = ? AND attempt_count = ? AND COALESCE(last_error_code, '') = ?`,
			video.ID, status, number, code)
	}
	makeDue := func() {
		t.Helper()
		dbExec(t, db, "UPDATE video_cleanup_jobs SET next_run_at = TIMESTAMPADD(SECOND, -1, UTC_TIMESTAMP(6)) WHERE video_id = ?", video.ID)
	}
	if err := os.Rename(stagingPath, stagingPath+".held"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(stagingPath, 0700); err != nil {
		t.Fatal(err)
	}
	run("pending", "SOURCE_CLEANUP_FAILED", 1)
	if err := os.Remove(stagingPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(stagingPath+".held", stagingPath); err != nil {
		t.Fatal(err)
	}
	makeDue()
	run("pending", "INDEX_WRITE_PENDING", 2)
	releaseWrite()
	select {
	case err := <-wrote:
		if err == nil || !strings.Contains(err.Error(), "HTTP 503") {
			t.Fatalf("expected ambiguous delivery failure: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("interrupted writer did not return")
	}
	dbExec(t, db, "UPDATE index_vector_writes SET write_until = TIMESTAMPADD(SECOND, -1, UTC_TIMESTAMP(6)) WHERE build_id = ?", build)
	makeDue()
	run("pending", "VECTOR_CLEANUP_FAILED", 3)
	if worked, err := worker.RunNext(t.Context()); err != nil || worked {
		t.Fatalf("retry did not respect its backoff: %v %v", worked, err)
	}
	makeDue()
	run("succeeded", "", 4)
	wantStatus(t, request(handler, "DELETE", path, token, "", nil), 204)
	wantStatus(t, putUpload(t, handler, upload, []byte(srtA)), 404)
	for _, path := range []string{stagingPath, sourcePath} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("original object still exists: %v", err)
		}
	}
	if _, err := files.OpenFrame(unique); !os.IsNotExist(err) {
		t.Fatalf("unshared frame still exists: %v", err)
	}
	kept, err := files.OpenFrame(shared.digest)
	if err != nil {
		t.Fatalf("cleanup removed another video's frame: %v", err)
	}
	_ = kept.Close()
	mu.Lock()
	if len(vectors) != 1 || !vectors[foreign] || deleteCalls != 3 {
		t.Errorf("cleanup did not preserve the foreign scope: %v, %d calls", vectors, deleteCalls)
	}
	mu.Unlock()
	logger.Info("cleanup verified", "request_id", requestID, "video_id", video.ID, "owned_builds_removed", 2,
		"foreign_builds_preserved", 1, "shared_frames_preserved", 1)
	var events []json.RawMessage
	for _, event := range bytes.Split(bytes.TrimSpace(logs.Bytes()), []byte("\n")) {
		events = append(events, json.RawMessage(event))
	}
	writeEngineeringEvidence(t, "deletion-cleanup-trace.json", events)
}
