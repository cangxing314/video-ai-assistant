package apiserver

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"videoassistant/backend/internal/indexing"
)

func TestRecordVerifiedTestBuild(t *testing.T) {
	db, _, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "record-build", "password": "fixture password"})
	_, delivery := queuedSource(t, db, handler, token, srtA)
	var versionID string
	if err := db.QueryRow("SELECT version_id FROM processing_tasks WHERE id = ?", delivery.TaskID).Scan(&versionID); err != nil {
		t.Fatal(err)
	}
	segmentIDs := []string{uuid.NewString(), uuid.NewString()}
	for ordinal, id := range segmentIDs {
		dbExec(t, db, `INSERT INTO segments (id, version_id, modality, ordinal, start_ms, end_ms, content)
			VALUES (?, ?, 'transcript', ?, 0, 1000, ?)`, id, versionID, ordinal, fmt.Sprintf("cue %d", ordinal))
	}
	input, err := indexing.PrepareTranscript(t.Context(), db, owner.ID, versionID)
	if err != nil {
		t.Fatal(err)
	}
	buildID := uuid.NewString()
	const collection = "transcript_synthetic_v1"
	var rows []map[string]any
	for _, segment := range input.Segments {
		rows = append(rows, map[string]any{
			"vector_id": buildID + ":" + segment.SegmentID, "segment_id": segment.SegmentID,
			"owner_id": owner.ID, "version_id": versionID, "modality": "transcript",
			"index_build_id": buildID, "vector": segment.Vector,
		})
	}
	var driftDuringSearch atomic.Bool
	milvus := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var response any = map[string]any{}
		switch r.URL.Path {
		case "/v2/vectordb/collections/load":
		case "/v2/vectordb/collections/get_load_state":
			response = map[string]any{"loadState": "LoadStateLoaded"}
		case "/v2/vectordb/entities/query":
			var request struct{ Filter string }
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
				http.Error(w, "invalid filter", http.StatusBadRequest)
				return
			}
			count := 0
			if request.Filter == fmt.Sprintf("index_build_id == %q", buildID) {
				count = len(rows)
			}
			response = []map[string]int{{"count(*)": count}}
		case "/v2/vectordb/entities/get":
			response = rows
		case "/v2/vectordb/entities/search":
			if driftDuringSearch.Load() {
				if _, err := db.Exec("UPDATE segments SET content = 'changed fixture' WHERE id = ?", segmentIDs[0]); err != nil {
					t.Error(err)
					http.Error(w, "could not change fixture", http.StatusInternalServerError)
					return
				}
			}
			hit := map[string]any{"distance": 1}
			for key, value := range rows[0] {
				hit[key] = value
			}
			response = []any{hit}
		default:
			t.Errorf("unexpected Milvus path %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": response})
	}))
	defer milvus.Close()

	if result, err := indexing.RecordTranscriptTestBuild(t.Context(), db, milvus.URL, uuid.NewString(), input); err == nil || result.Recorded {
		t.Fatalf("unverified build yielded %+v, %v", result, err)
	}
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM index_builds")
	for range 2 {
		result, err := indexing.RecordTranscriptTestBuild(t.Context(), db, milvus.URL, buildID, input)
		if err != nil || !result.Recorded || result.BuildID != buildID || result.Verified != 2 {
			t.Fatalf("record build yielded %+v, %v", result, err)
		}
	}
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM index_builds")
	const config = `{"embedder":"synthetic-sha256-v1","dimension":4,"metric":"COSINE","index_type":"FLAT"}`
	var manifestJSON []byte
	err = db.QueryRow(`SELECT manifest FROM index_builds WHERE id = ? AND version_id = ? AND modality = 'transcript'
		AND collection_name = ? AND execution_epoch = 0 AND status = 'verified' AND expected_count = 2
		AND config = CAST(? AS JSON) AND config_sha256 = ?`, buildID, versionID, collection, config,
		fmt.Sprintf("%x", sha256.Sum256([]byte(config)))).Scan(&manifestJSON)
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		OwnerID    string   `json:"owner_id"`
		SegmentIDs []string `json:"segment_ids"`
	}
	if err := json.Unmarshal(manifestJSON, &manifest); err != nil || manifest.OwnerID != owner.ID || !slices.Equal(manifest.SegmentIDs, segmentIDs) {
		t.Fatalf("unexpected stored manifest %s, %v", manifestJSON, err)
	}

	dbExec(t, db, "UPDATE index_builds SET expected_count = 3 WHERE id = ?", buildID)
	if _, err := indexing.RecordTranscriptTestBuild(t.Context(), db, milvus.URL, buildID, input); !errors.Is(err, indexing.ErrTestBuildConflict) {
		t.Fatalf("conflicting build ID should fail, got %v", err)
	}
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM index_builds WHERE expected_count = 3")
	dbExec(t, db, "UPDATE index_builds SET expected_count = 2 WHERE id = ?", buildID)
	driftDuringSearch.Store(true)
	if _, err := indexing.RecordTranscriptTestBuild(t.Context(), db, milvus.URL, buildID, input); err == nil || !strings.Contains(err.Error(), "transcript changed") {
		t.Fatalf("changed input should fail, got %v", err)
	}
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM index_publications")
}
