package apiserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"videoassistant/backend/internal/collections"
	"videoassistant/backend/internal/conversations"
	"videoassistant/backend/internal/indexing"
)

func TestSearchManifestScopeTranscriptReportsCoverageAndRechecksEarlierMembers(t *testing.T) {
	db, files, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "scope-search-owner", "password": "fixture password"})
	other, _ := registerAndLogin(t, handler, map[string]string{"account": "scope-search-other", "password": "fixture password"})
	repo := conversations.NewRepository(testGORM(t, db))
	a, b, pending, versionless := addVideo(t, db, owner.ID), addVideo(t, db, owner.ID), addVideo(t, db, owner.ID), addVideo(t, db, owner.ID)
	dbExec(t, db, "UPDATE videos SET title = '第一段素材' WHERE id = ?", a)
	first := seedConversationSource(t, db, files, a, 1, "第一段素材的字幕", 35)
	second := seedConversationSource(t, db, files, b, 1, "第二段素材的字幕", 85)
	insertConversationTestVersion(t, db, pending, 1)
	aBuild := insertSearchableTestTranscriptBuild(t, db, owner.ID, first.version, first.cue)
	bBuild := insertSearchableTestTranscriptBuild(t, db, owner.ID, second.version, second.cue)
	dbExec(t, db, `INSERT INTO index_publications (version_id, modality, build_id) VALUES (?, 'transcript', ?), (?, 'transcript', ?)`,
		first.version, aBuild, second.version, bBuild)

	created := request(handler, "POST", collectionsURL, token, "scope-search", map[string]string{"title": "混合覆盖合集"})
	wantStatus(t, created, http.StatusCreated)
	path := collectionsURL + "/" + readResponse[collections.Collection](t, created).ID
	var revision uint64
	for _, video := range []string{a, b, pending, versionless} {
		added := request(handler, "PUT", path+"/items/"+video, token, "", nil)
		wantStatus(t, added, http.StatusOK)
		revision = readResponse[collections.Collection](t, added).Revision
	}
	opened := request(handler, "POST", path+"/conversations", token, "scope-search", map[string]uint64{"revision": revision})
	wantStatus(t, opened, http.StatusCreated)
	id := readResponse[conversations.CollectionConversation](t, opened).ID
	manifest, err := repo.BuildRetrievalManifest(t.Context(), owner.ID, id)
	if err != nil {
		t.Fatal(err)
	}

	filter := func(build, version string) string {
		return fmt.Sprintf(`index_build_id == "%s" and owner_id == "%s" and version_id == "%s" and modality == "transcript"`, build, owner.ID, version)
	}
	var aCalls, bCalls, expectedACalls atomic.Int32
	var removeFirst atomic.Bool
	milvus := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data any = map[string]any{}
		switch r.URL.Path {
		case "/v2/vectordb/collections/load":
		case "/v2/vectordb/collections/get_load_state":
			data = map[string]any{"loadState": "LoadStateLoaded"}
		case "/v2/vectordb/entities/search":
			var input struct{ Filter string }
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Error(err)
				http.Error(w, "invalid fixture search", http.StatusBadRequest)
				return
			}
			switch input.Filter {
			case filter(aBuild, first.version):
				aCalls.Add(1)
				data = []any{map[string]any{
					"vector_id": aBuild + ":" + first.cue, "segment_id": first.cue, "owner_id": owner.ID,
					"version_id": first.version, "index_build_id": aBuild, "modality": "transcript", "distance": 0.9,
				}}
			case filter(bBuild, second.version):
				bCalls.Add(1)
				if removeFirst.Swap(false) {
					if aCalls.Load() != expectedACalls.Load() {
						t.Error("the first member was not searched before the second")
					}
					removed := request(handler, "DELETE", path+"/items/"+a, token, "", nil)
					if removed.Code != http.StatusNoContent {
						t.Errorf("could not remove first fixture member: %d", removed.Code)
					}
				}
				data = []any{}
			default:
				t.Errorf("unexpected search filter: %s", input.Filter)
				http.Error(w, "wrong build", http.StatusBadRequest)
				return
			}
		default:
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
	}))
	t.Cleanup(milvus.Close)
	options := indexing.TranscriptSearchOptions{MilvusEndpoint: milvus.URL, Query: "字幕", Limit: 2}
	validated := func(budget int, inaccessible int, videos, statuses []string) conversations.ManifestTranscriptScopeResult {
		t.Helper()
		result, err := repo.SearchManifestScopeTranscript(t.Context(), owner.ID, manifest, budget, options)
		if err != nil || result.ConversationID != id || result.InaccessibleMemberCount != inaccessible {
			t.Fatalf("unexpected scope search: %+v, %v", result, err)
		}
		var actualVideos, actualStatuses []string
		for _, member := range result.Members {
			actualVideos = append(actualVideos, member.VideoID)
			actualStatuses = append(actualStatuses, member.Status)
			if (member.Status == "searched") != (member.Result != nil) {
				t.Fatalf("unexpected coverage result for member %+v", member)
			}
		}
		if !slices.Equal(actualVideos, videos) || !slices.Equal(actualStatuses, statuses) {
			t.Fatalf("unexpected coverage %v %v", actualVideos, actualStatuses)
		}
		return result
	}
	if result, err := repo.SearchManifestScopeTranscript(t.Context(), other.ID, manifest, 2, options); !errors.Is(err, conversations.ErrNotFound) ||
		result.Members != nil || aCalls.Load() != 0 || bCalls.Load() != 0 {
		t.Fatalf("unauthorized scope search: %+v, %v", result, err)
	}
	videos := []string{a, b, pending, versionless}
	limited := validated(1, 0, videos, []string{"searched", "budget_exhausted", "no_published_index", "no_version"})
	if aCalls.Load() != 1 || bCalls.Load() != 0 {
		t.Fatal("scope search did not enforce the member budget")
	}
	member := limited.Members[0]
	if member.VideoTitle != "第一段素材" || member.Result.BuildID != aBuild || member.Result.VersionID != first.version ||
		len(member.Result.Hits) != 1 || member.Result.Hits[0].SegmentID != first.cue || member.Result.Hits[0].Content != first.text {
		t.Fatalf("unexpected searched member: %+v", member)
	}
	searched := validated(2, 0, videos, []string{"searched", "searched", "no_published_index", "no_version"})
	if hits := searched.Members[1].Result.Hits; hits == nil || len(hits) != 0 {
		t.Fatalf("a searched member with zero hits was misreported: %+v", hits)
	}
	dbExec(t, db, "UPDATE index_builds SET status = 'building' WHERE id = ?", bBuild)
	validated(2, 0, videos, []string{"searched", "index_unavailable", "no_published_index", "no_version"})
	dbExec(t, db, "UPDATE index_builds SET status = 'verified' WHERE id = ?", bBuild)
	expectedACalls.Store(aCalls.Load() + 1)
	removeFirst.Store(true)
	remaining := []string{b, pending, versionless}
	statuses := []string{"searched", "no_published_index", "no_version"}
	validated(2, 1, remaining, statuses)
	wantStatus(t, request(handler, "PUT", path+"/items/"+a, token, "", nil), http.StatusOK)
	validated(2, 1, remaining, statuses)

	single := request(handler, "POST", "/api/v1/videos/"+a+"/conversations", token, "single", map[string]string{"version_id": first.version})
	wantStatus(t, single, http.StatusCreated)
	singleID := readResponse[conversations.Conversation](t, single).ID
	manifest, err = repo.BuildRetrievalManifest(t.Context(), owner.ID, singleID)
	if err != nil {
		t.Fatal(err)
	}
	result, err := repo.SearchManifestScopeTranscript(t.Context(), owner.ID, manifest, 2, options)
	if err != nil || result.ConversationID != singleID || result.InaccessibleMemberCount != 0 || len(result.Members) != 1 {
		t.Fatalf("unexpected single-video scope result: %+v, %v", result, err)
	}
	entry := result.Members[0]
	if entry.VideoID != a || entry.Status != "searched" || entry.Result == nil || len(entry.Result.Hits) != 1 {
		t.Fatalf("unexpected single-video coverage: %+v", entry)
	}
}
