package apiserver

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"videoassistant/backend/internal/collections"
	"videoassistant/backend/internal/conversations"
	"videoassistant/backend/internal/indexing"
)

func TestSearchManifestTranscriptUsesFrozenBuildAndRechecksAccess(t *testing.T) {
	db, _, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "manifest-search-owner", "password": "fixture password"})
	other, _ := registerAndLogin(t, handler, map[string]string{"account": "manifest-search-other", "password": "fixture password"})
	repo := conversations.NewRepository(testGORM(t, db))
	type source struct {
		video, version, build, segment, outside, text string
	}
	verifiedBuild := func(version, segment string) string {
		t.Helper()
		return insertSearchableTestTranscriptBuild(t, db, owner.ID, version, segment)
	}
	seed := func(text string) source {
		t.Helper()
		video := addVideo(t, db, owner.ID)
		version := insertConversationTestVersion(t, db, video, 1)
		segment, outside := uuid.NewString(), uuid.NewString()
		dbExec(t, db, `INSERT INTO segments (id, version_id, modality, ordinal, start_ms, end_ms, content)
			VALUES (?, ?, 'transcript', 0, 0, 1000, ?), (?, ?, 'transcript', 1, 1000, 2000, '构建外片段')`,
			segment, version, text, outside, version)
		build := verifiedBuild(version, segment)
		dbExec(t, db, "INSERT INTO index_publications (version_id, modality, build_id) VALUES (?, 'transcript', ?)", version, build)
		return source{video: video, version: version, build: build, segment: segment, outside: outside, text: text}
	}
	a, b := seed("甲视频同一时间的字幕"), seed("乙视频同一时间的字幕")
	replacement := verifiedBuild(a.version, a.outside)
	pending := addVideo(t, db, owner.ID)
	insertConversationTestVersion(t, db, pending, 1)
	unrelated := seed("合集之外的字幕")
	collection := request(handler, "POST", collectionsURL, token, "manifest-search", map[string]string{"title": "合集检索"})
	wantStatus(t, collection, http.StatusCreated)
	path := collectionsURL + "/" + readResponse[collections.Collection](t, collection).ID
	var revision uint64
	for _, video := range []string{a.video, b.video, pending} {
		added := request(handler, "PUT", path+"/items/"+video, token, "", nil)
		wantStatus(t, added, http.StatusOK)
		revision = readResponse[collections.Collection](t, added).Revision
	}
	created := request(handler, "POST", path+"/conversations", token, "manifest", map[string]uint64{"revision": revision})
	wantStatus(t, created, http.StatusCreated)
	buildManifest := func(id string) conversations.RetrievalManifest {
		t.Helper()
		result, err := repo.BuildRetrievalManifest(t.Context(), owner.ID, id)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	manifest := buildManifest(readResponse[conversations.CollectionConversation](t, created).ID)
	single := request(handler, "POST", "/api/v1/videos/"+a.video+"/conversations", token, "single",
		map[string]string{"version_id": a.version})
	wantStatus(t, single, http.StatusCreated)
	singleManifest := buildManifest(readResponse[conversations.Conversation](t, single).ID)

	var searchCalls atomic.Int32
	var republish, removeDuringSearch atomic.Bool
	filterFor := func(s source) string {
		return fmt.Sprintf(`index_build_id == "%s" and owner_id == "%s" and version_id == "%s" and modality == "transcript"`, s.build, owner.ID, s.version)
	}
	vectorRow := func(s source, id string) map[string]any {
		return map[string]any{
			"index_build_id": s.build, "owner_id": owner.ID, "version_id": s.version, "modality": "transcript",
			"vector_id": s.build + ":" + id, "segment_id": id, "distance": 0.9,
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
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
				http.Error(w, "invalid query", http.StatusBadRequest)
				return
			}
			switch req.Filter {
			case filterFor(a):
				if republish.Swap(false) {
					if _, err := db.Exec("UPDATE index_publications SET build_id = ?, revision = 2 WHERE version_id = ?", replacement, a.version); err != nil {
						t.Error(err)
						http.Error(w, "fixture publication failed", http.StatusInternalServerError)
						return
					}
				}
				if removeDuringSearch.Swap(false) {
					removed := request(handler, "DELETE", path+"/items/"+a.video, token, "", nil)
					if removed.Code != http.StatusNoContent {
						t.Errorf("could not remove fixture member: %d", removed.Code)
						http.Error(w, "fixture removal failed", http.StatusInternalServerError)
						return
					}
				}
				data = []any{vectorRow(b, b.segment), vectorRow(a, a.outside), vectorRow(a, a.segment)}
			case filterFor(b):
				data = []any{vectorRow(a, a.segment), vectorRow(b, b.segment)}
			default:
				t.Errorf("unexpected Milvus filter: %q", req.Filter)
				http.Error(w, "unexpected publication", http.StatusBadRequest)
				return
			}
		default:
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
	}))
	t.Cleanup(milvus.Close)
	options := indexing.TranscriptSearchOptions{MilvusEndpoint: milvus.URL, Query: "字幕", Limit: 5}
	search := func(ownerID string, scope conversations.RetrievalManifest, video string) (conversations.ManifestTranscriptResult, error) {
		return repo.SearchManifestTranscript(t.Context(), ownerID, scope, video, options)
	}
	assertDenied := func(ownerID string, scope conversations.RetrievalManifest, video string, expected error) {
		t.Helper()
		result, err := search(ownerID, scope, video)
		if !errors.Is(err, expected) || result.VideoID != "" || len(result.Hits) != 0 {
			t.Fatalf("denied search returned %+v, %v; want %v", result, err, expected)
		}
	}
	assertHit := func(scope conversations.RetrievalManifest, s source) {
		t.Helper()
		result, err := search(owner.ID, scope, s.video)
		if err != nil || result.VideoID != s.video || result.VersionID != s.version || result.BuildID != s.build ||
			result.Revision != 1 || len(result.Hits) != 1 ||
			result.Hits[0] != (indexing.TranscriptSearchHit{SegmentID: s.segment, StartMS: 0, EndMS: 1000, Content: s.text, Score: 0.9}) {
			t.Fatalf("unexpected frozen search result: %+v, error %v", result, err)
		}
	}

	assertDenied(other.ID, manifest, a.video, indexing.ErrNoPublishedTranscript)
	assertDenied(owner.ID, manifest, pending, indexing.ErrNoPublishedTranscript)
	assertDenied(owner.ID, manifest, unrelated.video, conversations.ErrNotFound)
	if calls := searchCalls.Load(); calls != 0 {
		t.Fatalf("denied requests reached Milvus: %d", calls)
	}
	republish.Store(true)
	assertHit(manifest, a)
	assertHit(manifest, b)
	assertHit(singleManifest, a)
	removeDuringSearch.Store(true)
	assertDenied(owner.ID, manifest, a.video, indexing.ErrNoPublishedTranscript)
	wantStatus(t, request(handler, "PUT", path+"/items/"+a.video, token, "", nil), http.StatusOK)
	before := searchCalls.Load()
	assertDenied(owner.ID, manifest, a.video, indexing.ErrNoPublishedTranscript)
	dbExec(t, db, "UPDATE videos SET deleted_at = UTC_TIMESTAMP(6) WHERE id = ?", a.video)
	assertDenied(owner.ID, singleManifest, a.video, indexing.ErrNoPublishedTranscript)
	if calls := searchCalls.Load(); calls != before {
		t.Fatalf("revoked requests reached Milvus: %d additional calls", calls-before)
	}
}

func insertSearchableTestTranscriptBuild(t *testing.T, db *sql.DB, owner, version, segment string) string {
	t.Helper()
	build := uuid.NewString()
	const settings = `{"embedder":"synthetic-sha256-v1","dimension":4,"metric":"COSINE","index_type":"FLAT"}`
	dbExec(t, db, `INSERT INTO index_builds
		(id, version_id, modality, execution_epoch, config_sha256, config, collection_name, manifest, status, expected_count)
		VALUES (?, ?, 'transcript', 0, ?, ?, 'transcript_synthetic_v1',
			JSON_OBJECT('owner_id', ?, 'segment_ids', JSON_ARRAY(?)), 'verified', 1)`,
		build, version, fmt.Sprintf("%x", sha256.Sum256([]byte(settings))), settings, owner, segment)
	return build
}
