package apiserver

import (
	"bytes"
	"net/http"
	"testing"

	"videoassistant/backend/internal/collections"
	"videoassistant/backend/internal/conversations"
	"videoassistant/backend/internal/ingest"
)

func TestCollectionConversationEvidenceChecksPinnedVideoAndLiveMembership(t *testing.T) {
	db, files, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "collection-evidence-owner", "password": "fixture password"})
	_, outsider := registerAndLogin(t, handler, map[string]string{"account": "collection-evidence-other", "password": "fixture password"})
	created := request(handler, "POST", collectionsURL, token, "collection-evidence", map[string]string{"title": "合集证据"})
	wantStatus(t, created, http.StatusCreated)
	collection := collectionsURL + "/" + readResponse[collections.Collection](t, created).ID
	add := func(video string) uint64 {
		t.Helper()
		reply := request(handler, "PUT", collection+"/items/"+video, token, "", nil)
		wantStatus(t, reply, http.StatusOK)
		return readResponse[collections.Collection](t, reply).Revision
	}
	create := func(revision uint64, key string) string {
		t.Helper()
		reply := request(handler, "POST", collection+"/conversations", token, key, map[string]uint64{"revision": revision})
		wantStatus(t, reply, http.StatusCreated)
		return "/api/v1/conversations/" + readResponse[conversations.CollectionConversation](t, reply).ID
	}
	member := func(scope, video string) string { return scope + "/videos/" + video }
	assertSource := func(scope, video string, source conversationSource) {
		t.Helper()
		base := member(scope, video)
		cue := request(handler, "GET", base+"/evidence/transcript/"+source.cue, token, "", nil)
		wantStatus(t, cue, http.StatusOK)
		subtitle := readResponse[ingest.SourceEvidence](t, cue)
		if cue.Header().Get("Cache-Control") != "no-store" || subtitle.Kind != "transcript" || subtitle.VideoID != video ||
			subtitle.VersionID != source.version || subtitle.EvidenceID != source.cue || subtitle.Text == nil || *subtitle.Text != source.text ||
			subtitle.StartMS == nil || *subtitle.StartMS != 750 || subtitle.EndMS == nil || *subtitle.EndMS != 1250 {
			t.Fatalf("unexpected subtitle in collection conversation: %+v", subtitle)
		}
		reply := request(handler, "GET", base+"/evidence/frame/"+source.frame, token, "", nil)
		wantStatus(t, reply, http.StatusOK)
		frame := readResponse[ingest.SourceEvidence](t, reply)
		if reply.Header().Get("Cache-Control") != "no-store" || frame.Kind != "frame" || frame.VideoID != video ||
			frame.VersionID != source.version || frame.EvidenceID != source.frame || frame.SHA256 != source.digest ||
			frame.TimestampUS == nil || *frame.TimestampUS != 875321 || frame.ImageURL != base+"/frames/"+source.frame+"/image" {
			t.Fatalf("unexpected frame in collection conversation: %+v", frame)
		}
		jpeg := request(handler, "GET", frame.ImageURL, token, "", nil)
		wantStatus(t, jpeg, http.StatusOK)
		if jpeg.Header().Get("Cache-Control") != "private, no-store" || jpeg.Header().Get("Content-Type") != "image/jpeg" ||
			!bytes.Equal(jpeg.Body.Bytes(), source.jpeg) {
			t.Fatal("collection conversation returned the wrong JPEG")
		}
	}
	assertMissing := func(base string, source conversationSource, accessToken string) {
		t.Helper()
		for _, path := range []string{
			"/evidence/transcript/" + source.cue,
			"/evidence/frame/" + source.frame,
			"/frames/" + source.frame + "/image",
		} {
			reply := request(handler, "GET", base+path, accessToken, "", nil)
			wantStatus(t, reply, http.StatusNotFound)
			wantCode(t, reply, "NOT_FOUND")
		}
	}

	a, b, pending, extra := addVideo(t, db, owner.ID), addVideo(t, db, owner.ID), addVideo(t, db, owner.ID), addVideo(t, db, owner.ID)
	originalA := seedConversationSource(t, db, files, a, 1, "素材甲原文", 40)
	originalB := seedConversationSource(t, db, files, b, 1, "素材乙原文", 120)
	add(a)
	add(b)
	revision := add(pending)
	scope := create(revision, "original-scope")
	assertSource(scope, a, originalA)
	assertSource(scope, b, originalB)
	assertMissing(member(scope, a), originalB, token)
	assertMissing(member(scope, b), originalA, token)
	assertMissing(member(scope, a), originalA, outsider)
	assertMissing(scope, originalA, token)
	wantStatus(t, request(handler, "GET", member(scope, a)+"/frames/"+originalA.frame+"/image", "", "", nil), http.StatusUnauthorized)
	wantStatus(t, request(handler, "GET", member(scope, a)+"/evidence/web/"+originalA.cue, token, "", nil), http.StatusBadRequest)
	single := request(handler, "POST", "/api/v1/videos/"+a+"/conversations", token, "single", map[string]string{"version_id": originalA.version})
	wantStatus(t, single, http.StatusCreated)
	assertMissing(member("/api/v1/conversations/"+readResponse[conversations.Conversation](t, single).ID, a), originalA, token)

	nextA := seedConversationSource(t, db, files, a, 2, "素材甲更新版原文", 200)
	dbExec(t, db, "UPDATE videos SET active_version_id = ? WHERE id = ?", nextA.version, a)
	moved := request(handler, "PATCH", collection+"/items/order", token, "", map[string]any{
		"video_id": b, "before_video_id": a, "revision": revision,
	})
	wantStatus(t, moved, http.StatusOK)
	assertSource(scope, a, originalA)
	assertSource(scope, b, originalB)
	assertMissing(member(scope, a), nextA, token)
	ready := seedConversationSource(t, db, files, pending, 1, "稍后就绪的素材", 90)
	added := seedConversationSource(t, db, files, extra, 1, "快照之后加入的素材", 160)
	add(extra)
	assertMissing(member(scope, pending), ready, token)
	assertMissing(member(scope, extra), added, token)

	wantStatus(t, request(handler, "DELETE", collection+"/items/"+a, token, "", nil), http.StatusNoContent)
	assertMissing(member(scope, a), originalA, token)
	currentRevision := add(a)
	assertMissing(member(scope, a), originalA, token)
	refreshed := create(currentRevision, "refresh-scope")
	assertSource(refreshed, a, nextA)
	assertMissing(member(refreshed, a), originalA, token)
	dbExec(t, db, "UPDATE videos SET deleted_at = UTC_TIMESTAMP(6) WHERE id = ?", b)
	assertMissing(member(scope, b), originalB, token)
	assertMissing(member(refreshed, b), originalB, token)
}
