package apiserver

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"videoassistant/backend/internal/collections"
	"videoassistant/backend/internal/conversations"
)

func TestWebSourceReadsSavedExcerptOnlyWithinItsOwnedRun(t *testing.T) {
	db, _, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "web-source-owner", "password": "fixture password"})
	other, outsider := registerAndLogin(t, handler, map[string]string{"account": "web-source-other", "password": "fixture password"})
	video := addVideo(t, db, owner.ID)
	version := insertConversationTestVersion(t, db, video, 1)
	created := request(handler, "POST", "/api/v1/videos/"+video+"/conversations", token, "web-source",
		map[string]string{"version_id": version})
	wantStatus(t, created, http.StatusCreated)
	conversation := readResponse[conversations.Conversation](t, created).ID

	run := insertWebSourceTestRun(t, db, owner.ID, conversation, version)
	anotherRun := insertWebSourceTestRun(t, db, owner.ID, conversation, version)
	inconsistentOwner := insertWebSourceTestRun(t, db, other.ID, conversation, version)
	replacement := insertConversationTestVersion(t, db, video, 2)
	inconsistentVersion := insertWebSourceTestRun(t, db, owner.ID, conversation, replacement)
	dbExec(t, db, "UPDATE videos SET active_version_id = ? WHERE id = ?", replacement, video)

	var networkRequests atomic.Int32
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		networkRequests.Add(1)
		_, _ = w.Write([]byte("网页的后来版本"))
	}))
	t.Cleanup(remote.Close)
	fetchedAt := time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC)
	const title, excerpt = "网页标题", "抓取时已保存的网页片段"
	url := remote.URL + "/article?q=source#section"
	source := uuid.NewString()
	insert := func(run, id, address string) {
		t.Helper()
		dbExec(t, db, `INSERT INTO web_sources (run_id, id, url, title, excerpt, fetched_at)
			VALUES (?, ?, ?, ?, ?, ?)`, run, id, address, title, excerpt, fetchedAt)
	}
	insert(run, source, url)
	insert(inconsistentOwner, source, url)
	insert(inconsistentVersion, source, url)
	unsafe := uuid.NewString()
	insert(run, unsafe, "javascript:alert(1)")

	path := webSourceTestPath(run, source)
	reply := request(handler, "GET", path, token, "", nil)
	wantStatus(t, reply, http.StatusOK)
	got := readResponse[conversations.WebSource](t, reply)
	if reply.Header().Get("Cache-Control") != "no-store" || got.Kind != "web" || got.RunID != run || got.SourceID != source ||
		got.URL != url || got.Title != title || got.Excerpt != excerpt || !got.FetchedAt.Equal(fetchedAt) {
		t.Fatalf("unexpected saved web source: %+v", got)
	}
	wantStatus(t, request(handler, "GET", path, "", "", nil), http.StatusUnauthorized)
	wantStatus(t, request(handler, "POST", path, token, "", nil), http.StatusMethodNotAllowed)
	wantStatus(t, request(handler, "GET", webSourceTestPath("bad-id", source), token, "", nil), http.StatusBadRequest)
	for _, denied := range []string{path, webSourceTestPath(inconsistentOwner, source)} {
		missing := request(handler, "GET", denied, outsider, "", nil)
		wantStatus(t, missing, http.StatusNotFound)
		wantCode(t, missing, "NOT_FOUND")
	}
	for _, denied := range []string{
		webSourceTestPath(anotherRun, source),
		webSourceTestPath(inconsistentVersion, source),
		webSourceTestPath(run, unsafe),
	} {
		missing := request(handler, "GET", denied, token, "", nil)
		wantStatus(t, missing, http.StatusNotFound)
		wantCode(t, missing, "NOT_FOUND")
	}
	dbExec(t, db, "UPDATE videos SET deleted_at = UTC_TIMESTAMP(6) WHERE id = ?", video)
	wantStatus(t, request(handler, "GET", path, token, "", nil), http.StatusNotFound)
	if calls := networkRequests.Load(); calls != 0 {
		t.Fatalf("web source lookup made %d network requests", calls)
	}
}

func TestWebSourceCollectionAccessRevocation(t *testing.T) {
	db, _, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "collection-web-source", "password": "fixture password"})
	_, outsider := registerAndLogin(t, handler, map[string]string{"account": "collection-web-other", "password": "fixture password"})
	a, b := addVideo(t, db, owner.ID), addVideo(t, db, owner.ID)
	version := insertConversationTestVersion(t, db, a, 1)
	insertConversationTestVersion(t, db, b, 1)
	created := request(handler, "POST", collectionsURL, token, "web-source", map[string]string{"title": "合集网页来源"})
	wantStatus(t, created, http.StatusCreated)
	collection := collectionsURL + "/" + readResponse[collections.Collection](t, created).ID
	wantStatus(t, request(handler, "PUT", collection+"/items/"+a, token, "", nil), http.StatusOK)
	added := request(handler, "PUT", collection+"/items/"+b, token, "", nil)
	wantStatus(t, added, http.StatusOK)
	revision := readResponse[collections.Collection](t, added).Revision
	captured := request(handler, "POST", collection+"/conversations", token, "web-source", map[string]uint64{"revision": revision})
	wantStatus(t, captured, http.StatusCreated)
	conversation := readResponse[conversations.CollectionConversation](t, captured).ID
	run := insertWebSourceTestRun(t, db, owner.ID, conversation, version)
	anotherRun := insertWebSourceTestRun(t, db, owner.ID, conversation, version)
	source := uuid.NewString()
	dbExec(t, db, `INSERT INTO web_sources (run_id, id, url, excerpt, fetched_at)
		VALUES (?, ?, 'https://example.invalid/reference', '历史网页片段', UTC_TIMESTAMP(6))`, run, source)
	path := webSourceTestPath(run, source)
	wantStatus(t, request(handler, "GET", path, token, "", nil), http.StatusOK)
	wantStatus(t, request(handler, "GET", path, outsider, "", nil), http.StatusNotFound)
	wantStatus(t, request(handler, "GET", webSourceTestPath(anotherRun, source), token, "", nil), http.StatusNotFound)

	moved := request(handler, "PATCH", collection+"/items/order", token, "", map[string]any{
		"video_id": b, "before_video_id": a, "revision": revision,
	})
	wantStatus(t, moved, http.StatusOK)
	wantStatus(t, request(handler, "GET", path, token, "", nil), http.StatusOK)
	// Removing a different member still revokes the run-wide citation.
	wantStatus(t, request(handler, "DELETE", collection+"/items/"+b, token, "", nil), http.StatusNoContent)
	wantStatus(t, request(handler, "GET", path, token, "", nil), http.StatusNotFound)
	wantStatus(t, request(handler, "PUT", collection+"/items/"+b, token, "", nil), http.StatusOK)
	wantStatus(t, request(handler, "GET", path, token, "", nil), http.StatusNotFound)
}

func insertWebSourceTestRun(t *testing.T, db *sql.DB, owner, conversation, version string) string {
	t.Helper()
	run := uuid.NewString()
	dbExec(t, db, `INSERT INTO runs (id, owner_id, conversation_id, version_id, kind, status, graph_revision, input_snapshot, limits)
		VALUES (?, ?, ?, ?, 'chat', 'succeeded', 'fixture', '{}', '{}')`, run, owner, conversation, version)
	return run
}

func webSourceTestPath(run, source string) string {
	return "/api/v1/runs/" + run + "/web-sources/" + source
}
