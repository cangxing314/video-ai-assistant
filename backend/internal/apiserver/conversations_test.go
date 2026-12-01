package apiserver

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"videoassistant/backend/internal/conversations"
)

func insertConversationTestVersion(t *testing.T, db *sql.DB, video string, revision int) string {
	t.Helper()
	version := uuid.NewString()
	dbExec(t, db, `INSERT INTO video_versions (id, video_id, revision, content_sha256, processing_config)
		VALUES (?, ?, ?, REPEAT('a', 64), '{}')`, version, video, revision)
	return version
}

func TestVideoConversationPinsOwnedVersionAndRechecksAccess(t *testing.T) {
	db, _, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "conversation-owner", "password": "fixture password"})
	otherUser, outsider := registerAndLogin(t, handler, map[string]string{"account": "conversation-other", "password": "fixture password"})
	createVideoWithVersion := func(owner string) (string, string) {
		t.Helper()
		video, version := addVideo(t, db, owner), uuid.NewString()
		dbExec(t, db, `INSERT INTO video_versions (id, video_id, revision, content_sha256, processing_config)
			VALUES (?, ?, 1, REPEAT('a', 64), '{}')`, version, video)
		return video, version
	}
	video, version := createVideoWithVersion(owner.ID)
	otherVideo, otherVersion := createVideoWithVersion(otherUser.ID)
	path := "/api/v1/videos/" + video + "/conversations"
	body := func(version string) map[string]string { return map[string]string{"version_id": version} }

	wantStatus(t, request(handler, "POST", path, "", "create", body(version)), http.StatusUnauthorized)
	wantStatus(t, request(handler, "POST", path, outsider, "create", body(version)), http.StatusNotFound)
	wantStatus(t, request(handler, "POST", path, token, "", body(version)), http.StatusBadRequest)
	wantStatus(t, request(handler, "POST", path, token, "bad-version", body("invalid")), http.StatusBadRequest)
	wrong := request(handler, "POST", path, token, "wrong-video-version", body(otherVersion))
	wantStatus(t, wrong, http.StatusConflict)
	wantCode(t, wrong, "VERSION_CHANGED")
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM conversations")

	start := make(chan struct{})
	responses := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() {
			<-start
			responses <- request(handler, "POST", path, token, "create", body(version))
		}()
	}
	close(start)
	var pinned conversations.Conversation
	for i := range 2 {
		reply := <-responses
		wantStatus(t, reply, http.StatusCreated)
		entry := readResponse[conversations.Conversation](t, reply)
		if uuid.Validate(entry.ID) != nil || entry.VideoID != video || entry.VersionID != version ||
			reply.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected conversation scope: %+v", entry)
		}
		if i == 0 {
			pinned = entry
		} else if entry != pinned {
			t.Fatal("concurrent identical requests created different conversations")
		}
	}
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM conversations")
	scopePath := "/api/v1/conversations/" + pinned.ID
	wantStatus(t, request(handler, "GET", scopePath, outsider, "", nil), http.StatusNotFound)
	wantStatus(t, request(handler, "GET", scopePath, "", "", nil), http.StatusUnauthorized)

	replacement := uuid.NewString()
	dbExec(t, db, `INSERT INTO video_versions (id, video_id, revision, content_sha256, processing_config)
		VALUES (?, ?, 2, REPEAT('b', 64), '{}')`, replacement, video)
	dbExec(t, db, "UPDATE videos SET active_version_id = ? WHERE id = ?", replacement, video)

	get := request(handler, "GET", scopePath, token, "", nil)
	wantStatus(t, get, http.StatusOK)
	if get.Header().Get("Cache-Control") != "no-store" || readResponse[conversations.Conversation](t, get) != pinned {
		t.Fatal("reading the conversation silently replaced its pinned version")
	}
	replay := request(handler, "POST", path, token, "create", body(version))
	wantStatus(t, replay, http.StatusCreated)
	if readResponse[conversations.Conversation](t, replay) != pinned {
		t.Fatal("idempotent replay switched the existing conversation")
	}
	stale := request(handler, "POST", path, token, "new-stale", body(version))
	wantStatus(t, stale, http.StatusConflict)
	wantCode(t, stale, "VERSION_CHANGED")
	conflict := request(handler, "POST", path, token, "create", body(replacement))
	wantStatus(t, conflict, http.StatusConflict)
	wantCode(t, conflict, "IDEMPOTENCY_CONFLICT")
	fresh := request(handler, "POST", path, token, "new-version", body(replacement))
	wantStatus(t, fresh, http.StatusCreated)
	if newScope := readResponse[conversations.Conversation](t, fresh); newScope.ID == pinned.ID || newScope.VersionID != replacement {
		t.Fatalf("new conversation did not select the accepted current version: %+v", newScope)
	}
	wantStatus(t, request(handler, "POST", "/api/v1/videos/"+otherVideo+"/conversations", outsider, "create", body(otherVersion)), http.StatusCreated)

	inconsistent := uuid.NewString()
	dbExec(t, db, "INSERT INTO conversations (id, owner_id, video_id, version_id) VALUES (?, ?, ?, ?)", inconsistent, owner.ID, video, otherVersion)
	wantStatus(t, request(handler, "GET", "/api/v1/conversations/"+inconsistent, token, "", nil), http.StatusNotFound)
	dbExec(t, db, "UPDATE videos SET owner_id = ? WHERE id = ?", otherUser.ID, video)
	wantStatus(t, request(handler, "GET", scopePath, token, "", nil), http.StatusNotFound)
	wantStatus(t, request(handler, "GET", scopePath, outsider, "", nil), http.StatusNotFound)
	wantStatus(t, request(handler, "POST", path, token, "create", body(version)), http.StatusNotFound)
	dbExec(t, db, "UPDATE videos SET owner_id = ?, deleted_at = UTC_TIMESTAMP(6) WHERE id = ?", owner.ID, video)
	wantStatus(t, request(handler, "GET", scopePath, token, "", nil), http.StatusNotFound)
	wantStatus(t, request(handler, "POST", path, token, "create", body(version)), http.StatusNotFound)
}

func TestConversationCreationRollsBackWhenIdempotencyCannotBeSaved(t *testing.T) {
	db, _, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "conversation-rollback", "password": "fixture password"})
	video, version := addVideo(t, db, owner.ID), uuid.NewString()
	dbExec(t, db, `INSERT INTO video_versions (id, video_id, revision, content_sha256, processing_config)
		VALUES (?, ?, 1, REPEAT('a', 64), '{}')`, version, video)
	dbExec(t, db, `CREATE TRIGGER fail_conversation_idempotency BEFORE INSERT ON idempotency_records FOR EACH ROW
		SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'fixture idempotency failure'`)
	path := "/api/v1/videos/" + video + "/conversations"
	input := map[string]string{"version_id": version}
	wantStatus(t, request(handler, "POST", path, token, "retry", input), http.StatusInternalServerError)
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM conversations")
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM idempotency_records")
	dbExec(t, db, "DROP TRIGGER fail_conversation_idempotency")
	wantStatus(t, request(handler, "POST", path, token, "retry", input), http.StatusCreated)
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM conversations")
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM idempotency_records")
}
