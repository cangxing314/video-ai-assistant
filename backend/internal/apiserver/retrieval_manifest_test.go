package apiserver

import (
	"database/sql"
	"errors"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"videoassistant/backend/internal/collections"
	"videoassistant/backend/internal/conversations"
	"videoassistant/backend/internal/indexing"
)

func TestVideoRetrievalManifestPinsPublicationForTheSavedVersion(t *testing.T) {
	db, _, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "video-manifest-owner", "password": "fixture password"})
	other, _ := registerAndLogin(t, handler, map[string]string{"account": "video-manifest-other", "password": "fixture password"})
	repo := conversations.NewRepository(testGORM(t, db))
	video := addVideo(t, db, owner.ID)
	version := insertConversationTestVersion(t, db, video, 1)
	created := request(handler, "POST", "/api/v1/videos/"+video+"/conversations", token, "manifest", map[string]string{"version_id": version})
	wantStatus(t, created, http.StatusCreated)
	conversation := readResponse[conversations.Conversation](t, created).ID

	get := func() conversations.RetrievalMember {
		t.Helper()
		result, err := repo.BuildRetrievalManifest(t.Context(), owner.ID, conversation)
		if err != nil || result.ScopeType != "video" || result.ConversationID != conversation ||
			result.CollectionID != "" || result.CollectionRevision != 0 || len(result.Members) != 1 {
			t.Fatalf("unexpected video manifest: %+v, error %v", result, err)
		}
		member := result.Members[0]
		if member.VideoID != video || member.VersionID == nil || *member.VersionID != version || member.Position != 1 || member.MembershipID != "" {
			t.Fatalf("unexpected video manifest member: %+v", member)
		}
		return member
	}
	if member := get(); member.TranscriptIndex != nil {
		t.Fatalf("unpublished version contained an index: %+v", member)
	}
	first := insertConversationTestTranscriptBuild(t, db, version, owner.ID)
	dbExec(t, db, "INSERT INTO index_publications (version_id, modality, build_id) VALUES (?, 'transcript', ?)", version, first)
	captured := get()
	wantFirst := indexing.TranscriptPublication{VersionID: version, Modality: "transcript", BuildID: first, Revision: 1}
	if captured.TranscriptIndex == nil || *captured.TranscriptIndex != wantFirst {
		t.Fatalf("manifest did not capture the first publication: %+v", captured.TranscriptIndex)
	}

	newVersion := insertConversationTestVersion(t, db, video, 2)
	newVersionBuild := insertConversationTestTranscriptBuild(t, db, newVersion, owner.ID)
	dbExec(t, db, "INSERT INTO index_publications (version_id, modality, build_id) VALUES (?, 'transcript', ?)", newVersion, newVersionBuild)
	dbExec(t, db, "UPDATE videos SET active_version_id = ? WHERE id = ?", newVersion, video)
	second := insertConversationTestTranscriptBuild(t, db, version, owner.ID)
	dbExec(t, db, "UPDATE index_publications SET build_id = ?, revision = 2 WHERE version_id = ? AND modality = 'transcript'", second, version)
	wantSecond := indexing.TranscriptPublication{VersionID: version, Modality: "transcript", BuildID: second, Revision: 2}
	if updated := get(); updated.TranscriptIndex == nil || *updated.TranscriptIndex != wantSecond || *captured.TranscriptIndex != wantFirst {
		t.Fatalf("republishing did not preserve the two manifest identities: first %+v, second %+v", captured.TranscriptIndex, updated.TranscriptIndex)
	}

	if result, err := repo.BuildRetrievalManifest(t.Context(), other.ID, conversation); !errors.Is(err, conversations.ErrNotFound) || result.Members != nil {
		t.Fatalf("another owner received a manifest: %+v, error %v", result, err)
	}
	dbExec(t, db, "UPDATE videos SET deleted_at = UTC_TIMESTAMP(6) WHERE id = ?", video)
	if result, err := repo.BuildRetrievalManifest(t.Context(), owner.ID, conversation); !errors.Is(err, conversations.ErrNotFound) || result.Members != nil {
		t.Fatalf("a deleted video produced a manifest: %+v, error %v", result, err)
	}
}

func TestCollectionRetrievalManifestKeepsOrderAndRejectsScopeChanges(t *testing.T) {
	db, _, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "collection-manifest-owner", "password": "fixture password"})
	repo := conversations.NewRepository(testGORM(t, db))
	created := request(handler, "POST", collectionsURL, token, "manifest", map[string]string{"title": "合集检索"})
	wantStatus(t, created, http.StatusCreated)
	collection := readResponse[collections.Collection](t, created)
	path := collectionsURL + "/" + collection.ID
	open := func(revision uint64, key string) string {
		t.Helper()
		reply := request(handler, "POST", path+"/conversations", token, key, map[string]uint64{"revision": revision})
		wantStatus(t, reply, http.StatusCreated)
		return readResponse[conversations.CollectionConversation](t, reply).ID
	}
	read := func(conversation string) conversations.RetrievalManifest {
		t.Helper()
		result, err := repo.BuildRetrievalManifest(t.Context(), owner.ID, conversation)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	empty := read(open(collection.Revision, "empty"))
	if empty.Members == nil || len(empty.Members) != 0 || empty.CollectionRevision != collection.Revision {
		t.Fatalf("unexpected empty manifest: %+v", empty)
	}
	a, b, c := addVideo(t, db, owner.ID), addVideo(t, db, owner.ID), addVideo(t, db, owner.ID)
	aVersion := insertConversationTestVersion(t, db, a, 1)
	bVersion := insertConversationTestVersion(t, db, b, 1)
	aBuild := insertConversationTestTranscriptBuild(t, db, aVersion, owner.ID)
	bBuild := insertConversationTestTranscriptBuild(t, db, bVersion, uuid.NewString())
	dbExec(t, db, `INSERT INTO index_publications (version_id, modality, build_id)
		VALUES (?, 'transcript', ?), (?, 'transcript', ?)`, aVersion, aBuild, bVersion, bBuild)
	var revision uint64
	for _, video := range []string{b, c, a} {
		added := request(handler, "PUT", path+"/items/"+video, token, "", nil)
		wantStatus(t, added, http.StatusOK)
		revision = readResponse[collections.Collection](t, added).Revision
	}
	conversation := open(revision, "original")
	result := read(conversation)
	if result.ScopeType != "collection" || result.ConversationID != conversation || result.CollectionID != collection.ID ||
		result.CollectionRevision != revision || len(result.Members) != 3 {
		t.Fatalf("unexpected collection manifest: %+v", result)
	}
	for i, video := range []string{b, c, a} {
		member := result.Members[i]
		if member.VideoID != video || member.Position != uint64(i+1) || uuid.Validate(member.MembershipID) != nil {
			t.Fatalf("unexpected member %d: %+v", i, member)
		}
		assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM collection_items WHERE collection_id = ? AND video_id = ? AND membership_id = ?",
			collection.ID, video, member.MembershipID)
	}
	pending, versionless, ready := result.Members[0], result.Members[1], result.Members[2]
	want := indexing.TranscriptPublication{VersionID: aVersion, Modality: "transcript", BuildID: aBuild, Revision: 1}
	if pending.VersionID == nil || *pending.VersionID != bVersion || pending.TranscriptIndex != nil ||
		versionless.VersionID != nil || versionless.TranscriptIndex != nil ||
		ready.TranscriptIndex == nil || *ready.TranscriptIndex != want {
		t.Fatalf("unexpected publication coverage: %+v", result.Members)
	}

	moved := request(handler, "PATCH", path+"/items/order", token, "", map[string]any{
		"video_id": a, "before_video_id": b, "revision": revision,
	})
	wantStatus(t, moved, http.StatusOK)
	revision = readResponse[collections.Collection](t, moved).Revision
	assertChanged := func(id string) {
		t.Helper()
		got, err := repo.BuildRetrievalManifest(t.Context(), owner.ID, id)
		if !errors.Is(err, conversations.ErrScopeChanged) || got.Members != nil {
			t.Fatalf("a changed collection produced a manifest: %+v, error %v", got, err)
		}
	}
	assertChanged(conversation)
	newConversation := open(revision, "relocated")
	refreshed := read(newConversation)
	if len(refreshed.Members) != 3 || refreshed.Members[0].VideoID != a || result.Members[0].VideoID != b {
		t.Fatalf("refresh failed to capture the new order: original %+v, refreshed %+v", result, refreshed)
	}
	bNew := insertConversationTestVersion(t, db, b, 2)
	dbExec(t, db, "UPDATE videos SET active_version_id = ? WHERE id = ?", bNew, b)
	assertChanged(newConversation)
	dbExec(t, db, "UPDATE videos SET active_version_id = ? WHERE id = ?", bVersion, b)
	read(newConversation)
	dbExec(t, db, "UPDATE videos SET deleted_at = UTC_TIMESTAMP(6) WHERE id = ?", a)
	assertChanged(newConversation)
}

func insertConversationTestTranscriptBuild(t *testing.T, db *sql.DB, version, manifestOwner string) string {
	t.Helper()
	build := uuid.NewString()
	dbExec(t, db, `INSERT INTO index_builds
		(id, version_id, modality, execution_epoch, config_sha256, config, collection_name, manifest, status, expected_count)
		VALUES (?, ?, 'transcript', 0, REPEAT('a', 64), '{}', 'fixture', JSON_OBJECT('owner_id', ?), 'verified', 1)`,
		build, version, manifestOwner)
	return build
}
