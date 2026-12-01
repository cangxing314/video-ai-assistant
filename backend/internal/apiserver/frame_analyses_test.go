package apiserver

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/hibiken/asynq"

	"videoassistant/backend/internal/config"
	"videoassistant/backend/internal/frames"
	"videoassistant/backend/internal/ingest"
	"videoassistant/backend/internal/modelquota"
	"videoassistant/backend/internal/tasks"
	"videoassistant/backend/internal/vision"
)

func TestFrameAnalysisUsesSingleAuthorizedJPEGAndAccountsForCalls(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg is needed for frame analysis fixtures")
	}
	db, files, _ := ingestFixture(t)
	var calls atomic.Int32
	var imageDigest atomic.Value
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := calls.Add(1)
		var body struct {
			Model    string
			Messages []struct {
				Content []struct {
					Text  string
					Image struct{ URL string } `json:"image_url"`
				}
			}
		}
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer fixture" ||
			uuid.Validate(r.Header.Get("X-Client-Request-Id")) != nil ||
			json.NewDecoder(r.Body).Decode(&body) != nil || body.Model != "fixture-vision" || len(body.Messages) != 1 ||
			len(body.Messages[0].Content) != 2 {
			t.Error("invalid vision provider request")
			w.WriteHeader(400)
			return
		}
		parts := body.Messages[0].Content
		raw, ok := strings.CutPrefix(parts[1].Image.URL, "data:image/jpeg;base64,")
		image, err := base64.StdEncoding.DecodeString(raw)
		if !ok || err != nil || fmt.Sprintf("%x", sha256.Sum256(image)) != imageDigest.Load() {
			t.Error("request did not contain precisely the saved JPEG")
		}
		w.Header().Set("X-Request-Id", fmt.Sprintf("fixture-vision-%d", call))
		if call == 3 {
			w.Header().Set("Content-Length", "100")
			_, _ = io.WriteString(w, "{}")
			return
		}
		text := "模拟画面解释"
		if strings.Contains(parts[0].Text, "Transcribe") {
			text = "原文 [?]"
		}
		output, _ := json.Marshal(map[string]any{"text": text, "uncertain": false})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "fixture-vision", "usage": map[string]int{"total_tokens": 37},
			"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]string{"content": string(output)}}},
		})
	}))
	defer model.Close()
	client, err := vision.NewClient(model.URL+"/v1", "fixture", "fixture-vision")
	if err != nil {
		t.Fatal(err)
	}
	ledger := modelquota.New(db, config.ModelQuotaConfig{Inflight: 2, DailyTokens: 100000, UserDailyTokens: 100000})
	repo := tasks.NewRepository(testGORM(t, db)).WithModelLedger(ledger)
	worker := tasks.NewWorker(repo, files, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, nil).WithVisionClient(client)
	handler := testHandlerWithModels(t, db, io.Discard, files, nil, client)
	_, token := registerAndLogin(t, handler, map[string]string{"account": "frame-vision-owner", "password": "test password"})
	_, other := registerAndLogin(t, handler, map[string]string{"account": "frame-vision-other", "password": "test password"})
	file := filepath.Join(t.TempDir(), "vision.mp4")
	cmd := exec.CommandContext(t.Context(), ffmpeg, "-nostdin", "-v", "error", "-f", "lavfi", "-i",
		"testsrc2=size=160x90:rate=4:duration=2", "-threads", "2", "-c:v", "libx264", file)
	if result, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("make vision fixture: %v %s", err, result)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	upload := declareUpload(t, handler, token, "vision-fixture", "video/mp4", data)
	wantStatus(t, putUpload(t, handler, upload, data), 204)
	create := request(handler, "POST", "/api/v1/videos", token, "vision-source",
		ingest.Selection{UploadID: upload.ID, Title: "No audio", SourceKind: "video", ProcessingOptions: []string{"chapters"}})
	wantStatus(t, create, 202)
	video := readResponse[ingest.Video](t, create)
	version, path := video.Transcript.VersionID, "/api/v1/videos/"+video.ID+"/frames"
	capture := func(at int) frames.Frame {
		t.Helper()
		result := request(handler, "POST", path, token, "", map[string]any{"version_id": version, "at_ms": at})
		wantStatus(t, result, 200)
		return readResponse[frames.Frame](t, result)
	}
	frame := capture(375)
	imageDigest.Store(frame.SHA256)
	route := path + "/" + frame.ID + "/analyses"
	begin := func(route, kind string) tasks.FrameAnalysis {
		t.Helper()
		result := request(handler, "POST", route, token, "", map[string]string{"version_id": version, "kind": kind})
		wantStatus(t, result, 202)
		return readResponse[tasks.FrameAnalysis](t, result)
	}
	body := map[string]string{"version_id": version, "kind": "ocr"}
	wantStatus(t, request(handler, "POST", route, other, "", body), 404)
	wantStatus(t, request(handler, "GET", route, other, "", nil), 404)
	wantStatus(t, request(handler, "POST", route, token, "", map[string]string{"version_id": uuid.NewString(), "kind": "ocr"}), 409)
	ocr, description := begin(route, "ocr"), begin(route, "describe")
	if again := begin(route, "ocr"); again.TaskID != ocr.TaskID || ocr.TaskID == description.TaskID {
		t.Fatal("frame operations lost their distinct and idempotent identities")
	}
	process := func(id string) {
		t.Helper()
		payload, err := json.Marshal(loadDelivery(t, db, id))
		if err != nil {
			t.Fatal(err)
		}
		if err := worker.ProcessTask(t.Context(), asynq.NewTask(tasks.EventType, payload)); err != nil {
			t.Fatal(err)
		}
	}
	process(ocr.TaskID)
	process(description.TaskID)
	process(ocr.TaskID)
	page := readResponse[ingest.FrameAnalysisPage](t, request(handler, "GET", route, token, "", nil))
	if page.FrameID != frame.ID || page.VersionID != version || page.TimestampUS != frame.TimestampUS ||
		len(page.Items) != 2 || page.Items[0].Result == nil || page.Items[0].Result.Text != "模拟画面解释" ||
		page.Items[1].Result == nil || !page.Items[1].Result.Uncertain || page.Items[1].Result.Text != "原文 [?]" {
		t.Fatalf("unexpected single-frame results: %+v", page)
	}
	if calls.Load() != 2 {
		t.Fatal("duplicate worker delivery made a second model call")
	}
	secondFrame := capture(875)
	imageDigest.Store(secondFrame.SHA256)
	unknown := begin(path+"/"+secondFrame.ID+"/analyses", "ocr")
	process(unknown.TaskID)
	wantTaskStatus(t, handler, "/api/v1/tasks/"+unknown.TaskID, token, "failed")
	assertSQLCount(t, db, 2, "SELECT COUNT(*) FROM usage_events WHERE status = 'settled' AND tokens = 37")
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM model_call_reservations WHERE status = 'unknown' AND provider_request_id = 'fixture-vision-3'")
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM segments")
}
