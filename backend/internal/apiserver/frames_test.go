package apiserver

import (
	"crypto/sha256"
	"fmt"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

	"videoassistant/backend/internal/frames"
	"videoassistant/backend/internal/ingest"
)

func TestManualScreenshotTracksOriginalFrameBeforeTranscript(t *testing.T) {
	binary, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg is required for frame test fixtures")
	}
	db, _, handler := ingestFixture(t)
	_, token := registerAndLogin(t, handler, map[string]string{"account": "frame-owner", "password": "test password"})
	_, other := registerAndLogin(t, handler, map[string]string{"account": "frame-outsider", "password": "test password"})
	file := filepath.Join(t.TempDir(), "silent.mp4")
	command := exec.CommandContext(t.Context(), binary, "-nostdin", "-v", "error", "-f", "lavfi", "-i",
		"testsrc2=size=160x90:rate=4:duration=3", "-threads", "2", "-c:v", "libx264", "-g", "12", file)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generate silent MP4: %v %s", err, output)
	}
	content, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	upload := declareUpload(t, handler, token, "frame-upload", "video/mp4", content)
	wantStatus(t, putUpload(t, handler, upload, content), 204)
	submit := request(handler, "POST", "/api/v1/videos", token, "frame-confirm",
		ingest.Selection{UploadID: upload.ID, Title: "Silent fixture", SourceKind: "video", ProcessingOptions: []string{"chapters"}})
	wantStatus(t, submit, 202)
	video := readResponse[ingest.Video](t, submit)
	version := video.Transcript.VersionID
	path := "/api/v1/videos/" + video.ID + "/frames"
	payload := func(version string, pos int64) map[string]any {
		return map[string]any{"version_id": version, "at_ms": pos}
	}
	wantStatus(t, request(handler, "POST", path, other, "", payload(version, 1000)), 404)
	wantStatus(t, request(handler, "POST", path, token, "", payload(uuid.NewString(), 1000)), 409)
	wantStatus(t, request(handler, "POST", path, token, "", payload(version, 3000)), 400)
	wantStatus(t, request(handler, "POST", path, token, "", map[string]string{"version_id": version}), 400)
	capture := func(at, expectedUS int64) frames.Frame {
		t.Helper()
		res := request(handler, "POST", path, token, "", payload(version, at))
		wantStatus(t, res, 200)
		frame := readResponse[frames.Frame](t, res)
		if uuid.Validate(frame.ID) != nil || frame.TimestampUS != expectedUS || frame.VersionID != version ||
			frame.Width != 160 || frame.Height != 90 {
			t.Fatalf("unexpected screenshot: %+v", frame)
		}
		return frame
	}
	first := capture(0, 0)
	middle := capture(1375, 1_250_000)
	if retry := capture(1499, 1_250_000); retry != middle {
		t.Fatalf("same frame did not reuse stable evidence: %+v %+v", middle, retry)
	}
	tail := capture(2999, 2_750_000)
	if first.SHA256 == tail.SHA256 || middle.ID == tail.ID {
		t.Fatal("separated timestamps returned the same frame")
	}
	assertSQLCount(t, db, 3, "SELECT COUNT(*) FROM video_frames")
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM segments")
	wantTaskStatus(t, handler, "/api/v1/tasks/"+video.TaskIDs[0], token, "queued")
	wantStatus(t, request(handler, "GET", path, other, "", nil), 404)
	list := request(handler, "GET", path, token, "", nil)
	wantStatus(t, list, 200)
	if page := readResponse[ingest.FramePage](t, list); page.VersionID != version || len(page.Items) != 3 || page.Items[0] != tail {
		t.Fatalf("unexpected frame listing: %+v", page)
	}
	imagePath := path + "/" + middle.ID + "/image"
	wantStatus(t, request(handler, "GET", imagePath, other, "", nil), 404)
	noModel := request(handler, "POST", path+"/"+middle.ID+"/analyses", token, "",
		map[string]string{"version_id": version, "kind": "ocr"})
	wantStatus(t, noModel, 503)
	wantCode(t, noModel, "VISION_MODEL_NOT_CONFIGURED")
	image := request(handler, "GET", imagePath, token, "", nil)
	wantStatus(t, image, 200)
	body := image.Body.Bytes()
	if fmt.Sprintf("%x", sha256.Sum256(body)) != middle.SHA256 || image.Header().Get("Content-Type") != "image/jpeg" ||
		image.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("screenshot image contract mismatch: %v", image.Header())
	}
	if dimensions, err := jpeg.DecodeConfig(image.Body); err != nil || dimensions.Width != 160 || dimensions.Height != 90 {
		t.Fatalf("invalid screenshot JPEG: %+v %v", dimensions, err)
	}
	subtitle := declareUpload(t, handler, token, "frames-subtitle", subrip, []byte(srtA))
	wantStatus(t, putUpload(t, handler, subtitle, []byte(srtA)), 204)
	sub := request(handler, "POST", "/api/v1/videos", token, "frame-subtitle-confirm",
		ingest.Selection{UploadID: subtitle.ID, Title: "Subtitle only", SourceKind: "subtitle", ProcessingOptions: []string{"chapters"}})
	wantStatus(t, sub, 202)
	text := readResponse[ingest.Video](t, sub)
	wantStatus(t, request(handler, "POST", "/api/v1/videos/"+text.ID+"/frames", token, "",
		payload(text.Transcript.VersionID, 0)), 404)
	dbExec(t, db, "UPDATE videos SET deleted_at = UTC_TIMESTAMP(6) WHERE id = ?", video.ID)
	wantStatus(t, request(handler, "GET", imagePath, token, "", nil), 404)
}
