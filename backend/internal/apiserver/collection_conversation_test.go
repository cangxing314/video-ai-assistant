package apiserver

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"videoassistant/backend/internal/collections"
	"videoassistant/backend/internal/conversations"
	"videoassistant/backend/migrations"
)

func TestCollectionConversationKeepsOrderVersionsAndMembershipIdentity(t *testing.T) {
	db, _, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "collection-scope-owner", "password": "fixture password"})
	_, outsider := registerAndLogin(t, handler, map[string]string{"account": "collection-scope-other", "password": "fixture password"})
	created := request(handler, "POST", collectionsURL, token, "new-collection", map[string]string{"title": "合集快照"})
	wantStatus(t, created, http.StatusCreated)
	collection := readResponse[collections.Collection](t, created)
	root := collectionsURL + "/" + collection.ID
	create := func(key string, revision uint64, want int) conversations.CollectionConversation {
		t.Helper()
		reply := request(handler, "POST", root+"/conversations", token, key, map[string]uint64{"revision": revision})
		wantStatus(t, reply, want)
		if want != http.StatusCreated {
			return conversations.CollectionConversation{}
		}
		if reply.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("collection conversation creation should not be cached")
		}
		return readResponse[conversations.CollectionConversation](t, reply)
	}
	empty := create("empty", collection.Revision, http.StatusCreated)
	if empty.ID == "" || empty.ScopeType != "collection" || empty.ScopeChanged || empty.Members == nil ||
		empty.SnapshotMemberCount != 0 || empty.InaccessibleMemberCount != 0 || empty.ReadyMemberCount != 0 || empty.UnreadyMemberCount != 0 {
		t.Fatalf("unexpected empty collection scope: %+v", empty)
	}
	add := func(video string) uint64 {
		t.Helper()
		reply := request(handler, "PUT", root+"/items/"+video, token, "", nil)
		wantStatus(t, reply, http.StatusOK)
		return readResponse[collections.Collection](t, reply).Revision
	}
	newVersion := func(video string, revision int) string {
		t.Helper()
		version := uuid.NewString()
		dbExec(t, db, `INSERT INTO video_versions (id, video_id, revision, content_sha256, processing_config)
			VALUES (?, ?, ?, REPEAT('a', 64), '{}')`, version, video, revision)
		return version
	}
	a, b, c := addVideo(t, db, owner.ID), addVideo(t, db, owner.ID), addVideo(t, db, owner.ID)
	versionB, versionC := newVersion(b, 1), newVersion(c, 1)
	add(a)
	add(b)
	revision := add(c)
	wantStatus(t, request(handler, "POST", root+"/conversations", outsider, "scope", map[string]uint64{"revision": revision}), http.StatusNotFound)
	create("", revision, http.StatusBadRequest)
	create("zero", 0, http.StatusBadRequest)
	stale := request(handler, "POST", root+"/conversations", token, "stale", map[string]uint64{"revision": revision - 1})
	wantStatus(t, stale, http.StatusConflict)
	wantCode(t, stale, "REVISION_CONFLICT")

	dbExec(t, db, `CREATE TRIGGER fail_snapshot_insert BEFORE INSERT ON conversation_collection_members FOR EACH ROW
		SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT = 'fixture collection snapshot failure'`)
	create("scope", revision, http.StatusInternalServerError)
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM conversations WHERE scope_type = 'collection'")
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM conversation_collection_members")
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM idempotency_records WHERE scope = 'conversation.create.collection' AND request_key = 'scope'")
	dbExec(t, db, "DROP TRIGGER fail_snapshot_insert")
	initial := create("scope", revision, http.StatusCreated)
	if uuid.Validate(initial.ID) != nil || initial.CollectionID != collection.ID || initial.CollectionRevision != revision ||
		initial.CurrentRevision != revision || initial.ScopeChanged || initial.SnapshotMemberCount != 3 || initial.InaccessibleMemberCount != 0 {
		t.Fatalf("unexpected initial scope: %+v", initial)
	}
	assertMembers := func(scope conversations.CollectionConversation, expected ...string) {
		t.Helper()
		var got []string
		for _, member := range scope.Members {
			got = append(got, member.VideoID)
		}
		if !slices.Equal(got, expected) {
			t.Fatalf("scope members = %v, want %v: %+v", got, expected, scope)
		}
	}
	assertMembers(initial, a, b, c)
	if initial.Members[0].VersionID != nil || initial.Members[1].VersionID == nil || *initial.Members[1].VersionID != versionB ||
		initial.Members[2].VersionID == nil || *initial.Members[2].VersionID != versionC {
		t.Fatalf("unexpected captured versions: %+v", initial.Members)
	}
	if replay := create("scope", revision, http.StatusCreated); replay.ID != initial.ID {
		t.Fatal("identical replay created a new collection conversation")
	}
	scopePath := "/api/v1/conversations/" + initial.ID
	wantStatus(t, request(handler, "GET", scopePath, outsider, "", nil), http.StatusNotFound)
	wantStatus(t, request(handler, "GET", scopePath, "", "", nil), http.StatusUnauthorized)
	get := func() conversations.CollectionConversation {
		t.Helper()
		reply := request(handler, "GET", scopePath, token, "", nil)
		wantStatus(t, reply, http.StatusOK)
		if reply.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("collection conversation read should not be cached")
		}
		return readResponse[conversations.CollectionConversation](t, reply)
	}

	newVersion(a, 1)
	nextB := newVersion(b, 2)
	dbExec(t, db, "UPDATE videos SET active_version_id = ? WHERE id = ?", nextB, b)
	changedVersion := get()
	if !changedVersion.ScopeChanged || changedVersion.CurrentRevision != revision || changedVersion.InaccessibleMemberCount != 0 ||
		changedVersion.Members[0].VersionID != nil || *changedVersion.Members[1].VersionID != versionB {
		t.Fatalf("member version drift should be visible without replacing the snapshot: %+v", changedVersion)
	}

	move := request(handler, "PATCH", root+"/items/order", token, "", map[string]any{
		"video_id": b, "before_video_id": a, "revision": revision,
	})
	wantStatus(t, move, http.StatusOK)
	assertMembers(get(), a, b, c)
	wantStatus(t, request(handler, "DELETE", root+"/items/"+b, token, "", nil), http.StatusNoContent)
	afterRemoval := get()
	assertMembers(afterRemoval, a, c)
	if afterRemoval.InaccessibleMemberCount != 1 {
		t.Fatalf("removed member is not accounted for: %+v", afterRemoval)
	}
	add(b)
	d := addVideo(t, db, owner.ID)
	newVersion(d, 1)
	currentRevision := add(d)
	dbExec(t, db, "UPDATE videos SET deleted_at = UTC_TIMESTAMP(6) WHERE id = ?", c)

	replayed := create("scope", revision, http.StatusCreated)
	assertMembers(replayed, a)
	if replayed.ID != initial.ID || !replayed.ScopeChanged || replayed.CurrentRevision != currentRevision ||
		replayed.SnapshotMemberCount != 3 || replayed.InaccessibleMemberCount != 2 ||
		replayed.Members[0].Position != initial.Members[0].Position {
		t.Fatalf("replay must keep the old scope and hide revoked membership records: %+v", replayed)
	}
	conflict := request(handler, "POST", root+"/conversations", token, "scope", map[string]uint64{"revision": currentRevision})
	wantStatus(t, conflict, http.StatusConflict)
	wantCode(t, conflict, "IDEMPOTENCY_CONFLICT")
	refreshed := create("new-scope", currentRevision, http.StatusCreated)
	assertMembers(refreshed, a, b, d)
	if refreshed.ID == initial.ID || refreshed.ScopeChanged || refreshed.SnapshotMemberCount != 3 ||
		refreshed.InaccessibleMemberCount != 0 || *refreshed.Members[1].VersionID != nextB {
		t.Fatalf("new scope did not capture the current collection: %+v", refreshed)
	}
	assertSQLCount(t, db, 3, "SELECT COUNT(*) FROM conversations WHERE scope_type = 'collection'")
	assertSQLCount(t, db, 6, "SELECT COUNT(*) FROM conversation_collection_members")
}

func TestCollectionConversationReportsPublishedIndexForPinnedMembers(t *testing.T) {
	db, _, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "collection-index-owner", "password": "fixture password"})
	created := request(handler, "POST", collectionsURL, token, "coverage", map[string]string{"title": "合集索引覆盖"})
	wantStatus(t, created, http.StatusCreated)
	collection := collectionsURL + "/" + readResponse[collections.Collection](t, created).ID
	add := func(video string) uint64 {
		t.Helper()
		reply := request(handler, "PUT", collection+"/items/"+video, token, "", nil)
		wantStatus(t, reply, http.StatusOK)
		return readResponse[collections.Collection](t, reply).Revision
	}
	publish := func(version, manifestOwner string) string {
		t.Helper()
		build := insertConversationTestTranscriptBuild(t, db, version, manifestOwner)
		dbExec(t, db, "INSERT INTO index_publications (version_id, modality, build_id) VALUES (?, 'transcript', ?)", version, build)
		return build
	}
	a, b, c := addVideo(t, db, owner.ID), addVideo(t, db, owner.ID), addVideo(t, db, owner.ID)
	aVersion := insertConversationTestVersion(t, db, a, 1)
	bVersion := insertConversationTestVersion(t, db, b, 1)
	publish(aVersion, owner.ID)
	add(a)
	add(b)
	revision := add(c)
	snapshot := request(handler, "POST", collection+"/conversations", token, "coverage", map[string]uint64{"revision": revision})
	wantStatus(t, snapshot, http.StatusCreated)
	initial := readResponse[conversations.CollectionConversation](t, snapshot)
	path := "/api/v1/conversations/" + initial.ID
	get := func() conversations.CollectionConversation {
		t.Helper()
		reply := request(handler, "GET", path, token, "", nil)
		wantStatus(t, reply, http.StatusOK)
		return readResponse[conversations.CollectionConversation](t, reply)
	}
	assertCoverage := func(scope conversations.CollectionConversation, ready, unready, inaccessible int, statuses ...string) {
		t.Helper()
		var actual []string
		for _, member := range scope.Members {
			actual = append(actual, member.QAIndexStatus)
		}
		if scope.SnapshotMemberCount != 3 || scope.ReadyMemberCount != ready || scope.UnreadyMemberCount != unready ||
			scope.InaccessibleMemberCount != inaccessible || !slices.Equal(actual, statuses) {
			t.Fatalf("unexpected coverage: %+v, want counts %d/%d/%d and statuses %v", scope, ready, unready, inaccessible, statuses)
		}
	}
	assertCoverage(initial, 1, 2, 0, "ready", "no_published_index", "no_version")
	bBuild := publish(bVersion, uuid.NewString())
	assertCoverage(get(), 1, 2, 0, "ready", "no_published_index", "no_version")
	dbExec(t, db, "UPDATE index_builds SET manifest = JSON_OBJECT('owner_id', ?), execution_epoch = 1 WHERE id = ?", owner.ID, bBuild)
	assertCoverage(get(), 1, 2, 0, "ready", "no_published_index", "no_version")
	dbExec(t, db, "UPDATE index_builds SET execution_epoch = 0, status = 'building' WHERE id = ?", bBuild)
	assertCoverage(get(), 1, 2, 0, "ready", "no_published_index", "no_version")
	dbExec(t, db, "UPDATE index_builds SET status = 'verified' WHERE id = ?", bBuild)
	ready := get()
	assertCoverage(ready, 2, 1, 0, "ready", "ready", "no_version")
	if ready.ScopeChanged {
		t.Fatal("an index publication changed the saved scope")
	}
	replay := request(handler, "POST", collection+"/conversations", token, "coverage", map[string]uint64{"revision": revision})
	wantStatus(t, replay, http.StatusCreated)
	replayed := readResponse[conversations.CollectionConversation](t, replay)
	assertCoverage(replayed, 2, 1, 0, "ready", "ready", "no_version")
	if replayed.ID != initial.ID {
		t.Fatal("replaying the request created a new snapshot")
	}

	bNew := insertConversationTestVersion(t, db, b, 2)
	newBuild := publish(bNew, owner.ID)
	dbExec(t, db, "UPDATE videos SET active_version_id = ? WHERE id = ?", bNew, b)
	cVersion := insertConversationTestVersion(t, db, c, 1)
	publish(cVersion, owner.ID)
	assertCoverage(get(), 2, 1, 0, "ready", "ready", "no_version")
	dbExec(t, db, "UPDATE index_publications SET build_id = ? WHERE version_id = ? AND modality = 'transcript'", newBuild, bVersion)
	assertCoverage(get(), 1, 2, 0, "ready", "no_published_index", "no_version")

	wantStatus(t, request(handler, "DELETE", collection+"/items/"+a, token, "", nil), http.StatusNoContent)
	assertCoverage(get(), 0, 2, 1, "no_published_index", "no_version")
	add(a)
	assertCoverage(get(), 0, 2, 1, "no_published_index", "no_version")
}

func TestCollectionConversationMigrationPreservesExistingMembersAndVideoScopes(t *testing.T) {
	db := testDatabase(t)
	applyMigrationFixtures(t, db, "", "000011_illustrated_notes.up.sql")
	owner, collection, version, chat := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	dbExec(t, db, "INSERT INTO users (id, account, password_hash) VALUES (?, 'collection-scope-migration', 'fixture')", owner)
	a, b := addVideo(t, db, owner), addVideo(t, db, owner)
	dbExec(t, db, "INSERT INTO collections (id, owner_id, title, next_position) VALUES (?, ?, 'Legacy collection', 3)", collection, owner)
	dbExec(t, db, `INSERT INTO collection_items (owner_id, collection_id, video_id, position)
		VALUES (?, ?, ?, 1), (?, ?, ?, 2)`, owner, collection, a, owner, collection, b)
	dbExec(t, db, `INSERT INTO video_versions (id, video_id, revision, content_sha256, processing_config)
		VALUES (?, ?, 1, REPEAT('a', 64), '{}')`, version, a)
	dbExec(t, db, "INSERT INTO conversations (id, owner_id, video_id, version_id) VALUES (?, ?, ?, ?)", chat, owner, a, version)

	if err := migrations.Apply(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	assertSQLCount(t, db, 2, "SELECT COUNT(DISTINCT membership_id) FROM collection_items WHERE collection_id = ? AND LENGTH(membership_id) = 36", collection)
	assertSQLCount(t, db, 1, `SELECT COUNT(*) FROM conversations
		WHERE id = ? AND scope_type = 'video' AND video_id = ? AND version_id = ? AND collection_id IS NULL`, chat, a, version)
	var before string
	if err := db.QueryRow("SELECT membership_id FROM collection_items WHERE collection_id = ? AND video_id = ?", collection, a).Scan(&before); err != nil {
		t.Fatal(err)
	}
	service := collections.NewService(collections.NewRepository(testGORM(t, db)), []byte("fixture"))
	if err := service.RemoveMember(t.Context(), owner, collection, a); err != nil {
		t.Fatal(err)
	}
	if _, err := service.AddMember(t.Context(), owner, collection, a); err != nil {
		t.Fatal(err)
	}
	assertSQLCount(t, db, 1, `SELECT COUNT(*) FROM collection_items
		WHERE collection_id = ? AND video_id = ? AND membership_id <> ? AND LENGTH(membership_id) = 36`, collection, a, before)
}
