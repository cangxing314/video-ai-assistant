package apiserver

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"videoassistant/backend/internal/indexing"
)

func TestPublishVerifiedTestBuild(t *testing.T) {
	db, _, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "publish-build", "password": "fixture password"})
	_, delivery := queuedSource(t, db, handler, token, srtA)
	var versionID string
	if err := db.QueryRow("SELECT version_id FROM processing_tasks WHERE id = ?", delivery.TaskID).Scan(&versionID); err != nil {
		t.Fatal(err)
	}
	segmentID := uuid.NewString()
	dbExec(t, db, `INSERT INTO segments (id, version_id, modality, ordinal, start_ms, end_ms, content)
		VALUES (?, ?, 'transcript', 0, 0, 1000, 'published cue')`, segmentID, versionID)
	input, err := indexing.PrepareTranscript(t.Context(), db, owner.ID, versionID)
	if err != nil {
		t.Fatal(err)
	}
	var unavailable atomic.Bool
	row := func(buildID string) map[string]any {
		return map[string]any{
			"vector_id": buildID + ":" + segmentID, "segment_id": segmentID, "owner_id": owner.ID, "version_id": versionID,
			"index_build_id": buildID, "modality": "transcript", "vector": input.Segments[0].Vector, "distance": 1,
		}
	}
	milvus := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Filter string   `json:"filter"`
			IDs    []string `json:"id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		var data any = map[string]any{}
		switch r.URL.Path {
		case "/v2/vectordb/collections/load":
		case "/v2/vectordb/collections/get_load_state":
			data = map[string]any{"loadState": "LoadStateLoaded"}
		case "/v2/vectordb/entities/query":
			count := 1
			if unavailable.Load() {
				count = 0
			}
			data = []map[string]int{{"count(*)": count}}
		case "/v2/vectordb/entities/get":
			if len(req.IDs) != 1 {
				t.Errorf("expected one vector ID, got %v", req.IDs)
				http.Error(w, "invalid vector ID", http.StatusBadRequest)
				return
			}
			buildID, _, _ := strings.Cut(req.IDs[0], ":")
			data = []any{row(buildID)}
		case "/v2/vectordb/entities/search":
			filter := strings.TrimPrefix(req.Filter, `index_build_id == "`)
			buildID, _, _ := strings.Cut(filter, `"`)
			data = []any{row(buildID)}
		default:
			t.Errorf("unexpected Milvus path %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
	}))
	defer milvus.Close()

	publish := func(buildID string, revision uint64) (indexing.TranscriptPublication, error) {
		return indexing.PublishTranscriptTestBuild(t.Context(), db, milvus.URL, buildID, input, revision)
	}
	wantPointer := func(buildID string, revision uint64) {
		t.Helper()
		var gotID string
		var gotRevision uint64
		err := db.QueryRow("SELECT build_id, revision FROM index_publications WHERE version_id = ? AND modality = 'transcript'", versionID).
			Scan(&gotID, &gotRevision)
		if err != nil || gotID != buildID || gotRevision != revision {
			t.Fatalf("pointer = %q at %d, %v; want %q at %d", gotID, gotRevision, err, buildID, revision)
		}
	}
	first, second, third := uuid.NewString(), uuid.NewString(), uuid.NewString()
	if _, err := publish(first, 0); !errors.Is(err, indexing.ErrVerifiedBuildRequired) {
		t.Fatalf("unrecorded build should be rejected, got %v", err)
	}
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM index_publications")
	for _, id := range []string{first, second, third} {
		if _, err := indexing.RecordTranscriptTestBuild(t.Context(), db, milvus.URL, id, input); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := publish(first, 1); !errors.Is(err, indexing.ErrPublicationRevision) {
		t.Fatalf("wrong first revision should be rejected, got %v", err)
	}
	for range 2 {
		if publication, err := publish(first, 0); err != nil || publication.BuildID != first || publication.Revision != 1 {
			t.Fatalf("first publication or replay = %+v, %v", publication, err)
		}
	}
	unavailable.Store(true)
	if _, err := publish(second, 1); err == nil || !strings.Contains(err.Error(), "Milvus has 0 rows") {
		t.Fatalf("unavailable vectors should block switching, got %v", err)
	}
	wantPointer(first, 1)
	unavailable.Store(false)

	type attempt struct {
		publication indexing.TranscriptPublication
		err         error
	}
	start := make(chan struct{})
	results := make(chan attempt, 2)
	for _, id := range []string{second, third} {
		go func() {
			<-start
			publication, err := publish(id, 1)
			results <- attempt{publication, err}
		}()
	}
	close(start)
	var winner string
	var conflicts int
	for range 2 {
		result := <-results
		switch {
		case errors.Is(result.err, indexing.ErrPublicationRevision):
			conflicts++
		case result.err == nil && result.publication.Revision == 2:
			winner = result.publication.BuildID
		default:
			t.Errorf("unexpected publication result: %+v, %v", result.publication, result.err)
		}
	}
	if (winner != second && winner != third) || conflicts != 1 {
		t.Fatalf("expected one switch and one revision conflict, got %q and %d conflicts", winner, conflicts)
	}
	wantPointer(winner, 2)
	assertSQLCount(t, db, 3, "SELECT COUNT(*) FROM index_builds WHERE status = 'verified'")
}
