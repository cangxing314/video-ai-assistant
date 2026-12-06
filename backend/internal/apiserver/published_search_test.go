package apiserver

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"videoassistant/backend/internal/indexing"
)

func TestSearchPublishedTranscriptRechecksEvidence(t *testing.T) {
	db, _, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "search-owner", "password": "fixture password"})
	other, _ := registerAndLogin(t, handler, map[string]string{"account": "search-other", "password": "fixture password"})
	_, delivery := queuedSource(t, db, handler, token, srtA)
	var versionID string
	if err := db.QueryRow("SELECT version_id FROM processing_tasks WHERE id = ?", delivery.TaskID).Scan(&versionID); err != nil {
		t.Fatal(err)
	}
	first, second, outside := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for ordinal, id := range []string{first, second, outside} {
		dbExec(t, db, `INSERT INTO segments (id, version_id, modality, ordinal, start_ms, end_ms, content)
			VALUES (?, ?, 'transcript', ?, ?, ?, ?)`, id, versionID, ordinal, ordinal*1000, (ordinal+1)*1000, fmt.Sprintf("字幕 %d", ordinal))
	}
	otherVideo, otherVersion, foreign := uuid.NewString(), uuid.NewString(), uuid.NewString()
	dbExec(t, db, `INSERT INTO videos (id, owner_id, title, source_kind, original_object_key)
		VALUES (?, ?, 'Other', 'subtitle', 'fixture')`, otherVideo, other.ID)
	dbExec(t, db, `INSERT INTO video_versions (id, video_id, revision, content_sha256, processing_config)
		VALUES (?, ?, 1, REPEAT('0', 64), '{}')`, otherVersion, otherVideo)
	dbExec(t, db, `INSERT INTO segments (id, version_id, modality, ordinal, start_ms, end_ms, content)
		VALUES (?, ?, 'transcript', 0, 0, 1000, 'private fixture')`, foreign, otherVersion)

	buildID := uuid.NewString()
	const config = `{"embedder":"synthetic-sha256-v1","dimension":4,"metric":"COSINE","index_type":"FLAT"}`
	manifest, err := json.Marshal(map[string]any{"owner_id": owner.ID, "segment_ids": []string{first, second}})
	if err != nil {
		t.Fatal(err)
	}
	dbExec(t, db, `INSERT INTO index_builds
		(id, version_id, modality, execution_epoch, config_sha256, config, collection_name, manifest, status, expected_count)
		VALUES (?, ?, 'transcript', 0, ?, ?, 'transcript_synthetic_v1', ?, 'verified', 2)`,
		buildID, versionID, fmt.Sprintf("%x", sha256.Sum256([]byte(config))), config, string(manifest))

	var searchCalls, changeDuringSearch atomic.Int32
	row := func(id, build string, score float64) map[string]any {
		return map[string]any{
			"vector_id": build + ":" + id, "segment_id": id, "owner_id": owner.ID, "version_id": versionID,
			"index_build_id": build, "modality": "transcript", "distance": score,
		}
	}
	milvus := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data any = map[string]any{}
		switch r.URL.Path {
		case "/v2/vectordb/collections/load":
		case "/v2/vectordb/collections/get_load_state":
			data = map[string]any{"loadState": "LoadStateLoaded"}
		case "/v2/vectordb/entities/search":
			searchCalls.Add(1)
			var req struct {
				Filter string
				Limit  int
			}
			wantFilter := fmt.Sprintf(`index_build_id == "%s" and owner_id == "%s" and version_id == "%s" and modality == "transcript"`, buildID, owner.ID, versionID)
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Filter != wantFilter || req.Limit != 6 {
				t.Errorf("unexpected search request %+v, %v", req, err)
				http.Error(w, "invalid search", http.StatusBadRequest)
				return
			}
			var changeError error
			switch changeDuringSearch.Load() {
			case 1:
				_, changeError = db.Exec("UPDATE index_publications SET revision = revision + 1 WHERE version_id = ?", versionID)
			case 2:
				_, changeError = db.Exec("UPDATE videos SET deleted_at = UTC_TIMESTAMP(6) WHERE owner_id = ?", owner.ID)
			}
			if changeError != nil {
				t.Error(changeError)
				http.Error(w, "could not change fixture", http.StatusInternalServerError)
				return
			}
			data = []any{row(second, uuid.NewString(), 1), row(foreign, buildID, 0.99), row(outside, buildID, 0.96),
				row(second, buildID, 0.9), row(first, buildID, 0.8), row(second, buildID, 0.7)}
		default:
			t.Errorf("unexpected Milvus path %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
	}))
	defer milvus.Close()
	search := func(userID string) (indexing.TranscriptSearchResult, error) {
		return indexing.SearchPublishedTranscript(t.Context(), db, milvus.URL, userID, versionID, "字幕 1", 6)
	}
	if _, err := search(owner.ID); !errors.Is(err, indexing.ErrNoPublishedTranscript) {
		t.Fatalf("unpublished build should be unavailable, got %v", err)
	}
	dbExec(t, db, `INSERT INTO index_publications (version_id, modality, build_id, revision) VALUES (?, 'transcript', ?, 1)`, versionID, buildID)
	if _, err := search(other.ID); !errors.Is(err, indexing.ErrNoPublishedTranscript) || searchCalls.Load() != 0 {
		t.Fatalf("unauthorized search reached Milvus or did not fail: %v", err)
	}
	result, err := search(owner.ID)
	want := []indexing.TranscriptSearchHit{
		{SegmentID: second, StartMS: 1000, EndMS: 2000, Content: "字幕 1", Score: 0.9},
		{SegmentID: first, StartMS: 0, EndMS: 1000, Content: "字幕 0", Score: 0.8},
	}
	if err != nil || result.BuildID != buildID || result.VersionID != versionID || result.Revision != 1 || !slices.Equal(result.Hits, want) {
		t.Fatalf("search result = %+v, %v; want hits %+v", result, err, want)
	}
	// The same-version segment omitted from the manifest must stay unavailable to keyword search.
	dbExec(t, db, "UPDATE segments SET content = 'ARM64 APK' WHERE id IN (?, ?, ?)", first, outside, foreign)
	hybrid := indexing.TranscriptSearchOptions{MilvusEndpoint: milvus.URL, Query: "ARM64 APK", Limit: 6, Hybrid: true}
	result, err = indexing.SearchPublishedTranscriptWithOptions(t.Context(), db, owner.ID, versionID, hybrid)
	if err != nil || len(result.Hits) != 2 || result.Hits[0].SegmentID != first || result.Hits[1].SegmentID != second {
		t.Fatalf("hybrid result included a foreign or unindexed segment, or ranked the direct match incorrectly: %+v, %v", result, err)
	}
	windowScope := func(actor string) *gorm.DB {
		return testGORM(t, db).Table("video_versions AS vv").
			Joins("JOIN videos AS v ON v.id = vv.video_id").
			Where("v.owner_id = ? AND v.deleted_at IS NULL", actor)
	}
	pub := result.TranscriptPublication
	window, err := indexing.ReadFrozenTranscriptWindow(t.Context(), windowScope(owner.ID), pub, first)
	if err != nil || len(window) != 2 || window[0].SegmentID != first || window[1].SegmentID != second {
		t.Fatalf("unexpected window or leaked unpublished cue: %+v, %v", window, err)
	}
	if window, err := indexing.ReadFrozenTranscriptWindow(t.Context(), windowScope(other.ID), pub, first); len(window) != 0 ||
		!errors.Is(err, indexing.ErrNoPublishedTranscript) {
		t.Fatalf("window crossed ownership: %+v, %v", window, err)
	}
	changeDuringSearch.Store(1)
	if result, err := search(owner.ID); !errors.Is(err, indexing.ErrPublicationRevision) || len(result.Hits) != 0 {
		t.Fatalf("search leaked hits after revision changed: %+v, %v", result, err)
	}
	changeDuringSearch.Store(2)
	if result, err := search(owner.ID); !errors.Is(err, indexing.ErrNoPublishedTranscript) || len(result.Hits) != 0 {
		t.Fatalf("search leaked hits after deletion: %+v, %v", result, err)
	}
	if window, err := indexing.ReadFrozenTranscriptWindow(t.Context(), windowScope(owner.ID), pub, first); len(window) != 0 ||
		!errors.Is(err, indexing.ErrNoPublishedTranscript) {
		t.Fatalf("window leaked following deletion: %+v, %v", window, err)
	}
}
