package apiserver

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"videoassistant/backend/internal/ingest"
)

func TestSourceEvidenceKeepsIdentityAndOriginalTimeAcrossVideos(t *testing.T) {
	db, files, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "evidence-owner", "password": "fixture password"})
	_, outsider := registerAndLogin(t, handler, map[string]string{"account": "evidence-other", "password": "fixture password"})

	var picture bytes.Buffer
	if err := jpeg.Encode(&picture, image.NewGray(image.Rect(0, 0, 3, 2)), nil); err != nil {
		t.Fatal(err)
	}
	frameDigest := fmt.Sprintf("%x", sha256.Sum256(picture.Bytes()))
	if err := files.StoreFrame(t.Context(), frameDigest, picture.Bytes()); err != nil {
		t.Fatal(err)
	}
	type source struct{ video, version, cue, frame, title, text string }
	create := func(title, text string) source {
		t.Helper()
		s := source{video: addVideo(t, db, owner.ID), version: uuid.NewString(), cue: uuid.NewString(),
			frame: uuid.NewString(), title: title, text: text}
		dbExec(t, db, "UPDATE videos SET title = ? WHERE id = ?", title, s.video)
		dbExec(t, db, `INSERT INTO video_versions (id, video_id, revision, duration_ms, content_sha256, processing_config)
			VALUES (?, ?, 1, 2000, REPEAT('a', 64), '{}')`, s.version, s.video)
		dbExec(t, db, `INSERT INTO segments (id, version_id, modality, ordinal, start_ms, end_ms, content)
			VALUES (?, ?, 'transcript', 0, 0, 1250, ?)`, s.cue, s.version, text)
		dbExec(t, db, `INSERT INTO video_frames (id, version_id, timestamp_us, sha256, width, height)
			VALUES (?, ?, 0, ?, 3, 2)`, s.frame, s.version, frameDigest)
		return s
	}
	first := create("材料 A", "原话 A\n  下一行")
	second := create("材料 B", "原话 B")
	path := func(video, version, kind, evidence string) string {
		return "/api/v1/videos/" + video + "/versions/" + version + "/evidence/" + kind + "/" + evidence
	}

	for _, s := range []source{first, second} {
		cueReply := request(handler, "GET", path(s.video, s.version, "transcript", s.cue), token, "", nil)
		wantStatus(t, cueReply, http.StatusOK)
		cue := readResponse[ingest.SourceEvidence](t, cueReply)
		if cueReply.Header().Get("Cache-Control") != "no-store" || cue.VideoID != s.video || cue.VersionID != s.version ||
			cue.EvidenceID != s.cue || cue.VideoTitle != s.title || cue.Kind != "transcript" ||
			cue.StartMS == nil || *cue.StartMS != 0 || cue.EndMS == nil || *cue.EndMS != 1250 ||
			cue.Text == nil || *cue.Text != s.text || cue.SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(s.text))) ||
			cue.TimestampUS != nil || cue.ImageURL != "" {
			t.Fatalf("unexpected original subtitle evidence: %+v", cue)
		}

		frameReply := request(handler, "GET", path(s.video, s.version, "frame", s.frame), token, "", nil)
		wantStatus(t, frameReply, http.StatusOK)
		frame := readResponse[ingest.SourceEvidence](t, frameReply)
		if frameReply.Header().Get("Cache-Control") != "no-store" || frame.VideoID != s.video || frame.VersionID != s.version ||
			frame.EvidenceID != s.frame || frame.VideoTitle != s.title || frame.Kind != "frame" ||
			frame.TimestampUS == nil || *frame.TimestampUS != 0 || frame.Width != 3 || frame.Height != 2 || frame.SHA256 != frameDigest ||
			frame.StartMS != nil || frame.EndMS != nil || frame.Text != nil {
			t.Fatalf("unexpected original frame evidence: %+v", frame)
		}
		imageReply := request(handler, "GET", frame.ImageURL, token, "", nil)
		wantStatus(t, imageReply, http.StatusOK)
		if !bytes.Equal(imageReply.Body.Bytes(), picture.Bytes()) {
			t.Fatal("the frame URL did not refer to the original JPEG")
		}
		wantStatus(t, request(handler, "GET", frame.ImageURL, outsider, "", nil), http.StatusNotFound)
	}

	activeCue := path(first.video, first.version, "transcript", first.cue)
	activeFrame := path(first.video, first.version, "frame", first.frame)
	wantStatus(t, request(handler, "GET", activeCue, "", "", nil), http.StatusUnauthorized)
	for _, route := range []string{activeCue, activeFrame} {
		wantStatus(t, request(handler, "GET", route, outsider, "", nil), http.StatusNotFound)
	}
	derived := uuid.NewString()
	dbExec(t, db, `INSERT INTO segments (id, version_id, modality, ordinal, start_ms, end_ms, content)
		VALUES (?, ?, 'visual', 0, 0, 1250, 'derived')`, derived, first.version)
	for _, route := range []string{
		path(first.video, second.version, "transcript", second.cue),
		path(first.video, first.version, "transcript", second.cue),
		path(first.video, first.version, "frame", second.frame),
		path(first.video, first.version, "frame", first.cue),
		path(first.video, first.version, "transcript", first.frame),
		path(first.video, first.version, "transcript", derived),
	} {
		wantStatus(t, request(handler, "GET", route, token, "", nil), http.StatusNotFound)
	}
	wantStatus(t, request(handler, "GET", path(first.video, first.version, "web", first.cue), token, "", nil), http.StatusBadRequest)
	wantStatus(t, request(handler, "GET", path(first.video, first.version, "transcript", "invalid"), token, "", nil), http.StatusBadRequest)

	replacement := uuid.NewString()
	dbExec(t, db, `INSERT INTO video_versions (id, video_id, revision, duration_ms, content_sha256, processing_config)
		VALUES (?, ?, 2, 2000, REPEAT('b', 64), '{}')`, replacement, first.video)
	dbExec(t, db, "UPDATE videos SET active_version_id = ? WHERE id = ?", replacement, first.video)
	wantStatus(t, request(handler, "GET", activeCue, token, "", nil), http.StatusNotFound)
	wantStatus(t, request(handler, "GET", activeFrame, token, "", nil), http.StatusNotFound)

	secondCue := path(second.video, second.version, "transcript", second.cue)
	wantStatus(t, request(handler, "GET", secondCue, token, "", nil), http.StatusOK)
	dbExec(t, db, "UPDATE videos SET deleted_at = UTC_TIMESTAMP(6) WHERE id = ?", second.video)
	wantStatus(t, request(handler, "GET", secondCue, token, "", nil), http.StatusNotFound)
	dbExec(t, db, "UPDATE users SET status = 'disabled' WHERE id = ?", owner.ID)
	wantStatus(t, request(handler, "GET", activeFrame, token, "", nil), http.StatusUnauthorized)
}
