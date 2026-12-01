package apiserver

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"videoassistant/backend/internal/conversations"
	"videoassistant/backend/internal/ingest"
	"videoassistant/backend/internal/storage"
)

type conversationSource struct {
	version, cue, frame, text, digest string
	jpeg                              []byte
}

func seedConversationSource(t *testing.T, db *sql.DB, files *storage.Local, video string, revision int, text string, brightness uint8) conversationSource {
	t.Helper()
	source := conversationSource{version: uuid.NewString(), cue: uuid.NewString(), frame: uuid.NewString(), text: text}
	img := image.NewGray(image.Rect(0, 0, 4, 2))
	for i := range img.Pix {
		img.Pix[i] = brightness
	}
	var picture bytes.Buffer
	if err := jpeg.Encode(&picture, img, nil); err != nil {
		t.Fatal(err)
	}
	source.jpeg = picture.Bytes()
	source.digest = fmt.Sprintf("%x", sha256.Sum256(source.jpeg))
	if err := files.StoreFrame(t.Context(), source.digest, source.jpeg); err != nil {
		t.Fatal(err)
	}
	dbExec(t, db, `INSERT INTO video_versions (id, video_id, revision, duration_ms, content_sha256, processing_config)
		VALUES (?, ?, ?, 2000, REPEAT('a', 64), '{}')`, source.version, video, revision)
	dbExec(t, db, `INSERT INTO segments (id, version_id, modality, ordinal, start_ms, end_ms, content)
		VALUES (?, ?, 'transcript', 0, 750, 1250, ?)`, source.cue, source.version, source.text)
	dbExec(t, db, `INSERT INTO video_frames (id, version_id, timestamp_us, sha256, width, height)
		VALUES (?, ?, 875321, ?, 4, 2)`, source.frame, source.version, source.digest)
	return source
}

func TestConversationEvidenceReadsPinnedVersionAndRechecksFrameAccess(t *testing.T) {
	db, files, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "chat-evidence-owner", "password": "fixture password"})
	other, outsider := registerAndLogin(t, handler, map[string]string{"account": "chat-evidence-other", "password": "fixture password"})
	video := addVideo(t, db, owner.ID)

	openConversation := func(video, version, key string) string {
		t.Helper()
		reply := request(handler, "POST", "/api/v1/videos/"+video+"/conversations", token, key, map[string]string{"version_id": version})
		wantStatus(t, reply, http.StatusCreated)
		return "/api/v1/conversations/" + readResponse[conversations.Conversation](t, reply).ID
	}
	original := seedConversationSource(t, db, files, video, 1, "会话最初的原文", 40)
	first := openConversation(video, original.version, "first-evidence")
	replacement := seedConversationSource(t, db, files, video, 2, "新版本相同时间的原文", 200)
	dbExec(t, db, "UPDATE videos SET active_version_id = ? WHERE id = ?", replacement.version, video)
	second := openConversation(video, replacement.version, "revised-evidence")
	differentVideo := addVideo(t, db, owner.ID)
	differentSource := seedConversationSource(t, db, files, differentVideo, 1, "另一素材同一时间的原文", 120)

	for _, item := range []struct {
		path string
		src  conversationSource
	}{{first, original}, {second, replacement}} {
		cuePath := item.path + "/evidence/transcript/" + item.src.cue
		cue := request(handler, "GET", cuePath, token, "", nil)
		wantStatus(t, cue, http.StatusOK)
		text := readResponse[ingest.SourceEvidence](t, cue)
		if cue.Header().Get("Cache-Control") != "no-store" || text.VideoID != video || text.VersionID != item.src.version ||
			text.Kind != "transcript" || text.EvidenceID != item.src.cue || text.Text == nil || *text.Text != item.src.text ||
			text.StartMS == nil || *text.StartMS != 750 || text.EndMS == nil || *text.EndMS != 1250 {
			t.Fatalf("unexpected conversation transcript: %+v", text)
		}
		framePath := item.path + "/evidence/frame/" + item.src.frame
		frame := request(handler, "GET", framePath, token, "", nil)
		wantStatus(t, frame, http.StatusOK)
		image := readResponse[ingest.SourceEvidence](t, frame)
		if image.Kind != "frame" || image.VersionID != item.src.version || image.VideoID != video || image.EvidenceID != item.src.frame ||
			image.TimestampUS == nil || *image.TimestampUS != 875321 || image.SHA256 != item.src.digest ||
			image.ImageURL != item.path+"/frames/"+item.src.frame+"/image" {
			t.Fatalf("unexpected conversation frame: %+v", image)
		}
		content := request(handler, "GET", image.ImageURL, token, "", nil)
		wantStatus(t, content, http.StatusOK)
		if content.Header().Get("Cache-Control") != "private, no-store" || content.Header().Get("Content-Type") != "image/jpeg" ||
			!bytes.Equal(content.Body.Bytes(), item.src.jpeg) {
			t.Fatal("the conversation image did not serve the pinned frame")
		}
		wantStatus(t, request(handler, "GET", cuePath, outsider, "", nil), http.StatusNotFound)
		wantStatus(t, request(handler, "GET", image.ImageURL, outsider, "", nil), http.StatusNotFound)
		wantStatus(t, request(handler, "GET", image.ImageURL, "", "", nil), http.StatusUnauthorized)
	}
	for _, url := range []string{
		first + "/evidence/transcript/" + replacement.cue,
		second + "/evidence/frame/" + original.frame,
		first + "/frames/" + replacement.frame + "/image",
		first + "/evidence/transcript/" + differentSource.cue,
		first + "/frames/" + differentSource.frame + "/image",
		"/api/v1/videos/" + video + "/versions/" + original.version + "/evidence/transcript/" + original.cue,
		"/api/v1/videos/" + video + "/frames/" + original.frame + "/image",
	} {
		wantStatus(t, request(handler, "GET", url, token, "", nil), http.StatusNotFound)
	}

	cuePath, imagePath := first+"/evidence/transcript/"+original.cue, first+"/frames/"+original.frame+"/image"
	dbExec(t, db, "UPDATE videos SET owner_id = ? WHERE id = ?", other.ID, video)
	for _, url := range []string{cuePath, imagePath} {
		wantStatus(t, request(handler, "GET", url, token, "", nil), http.StatusNotFound)
		wantStatus(t, request(handler, "GET", url, outsider, "", nil), http.StatusNotFound)
	}
	dbExec(t, db, "UPDATE videos SET owner_id = ?, deleted_at = UTC_TIMESTAMP(6) WHERE id = ?", owner.ID, video)
	wantStatus(t, request(handler, "GET", cuePath, token, "", nil), http.StatusNotFound)
	wantStatus(t, request(handler, "GET", imagePath, token, "", nil), http.StatusNotFound)
}
