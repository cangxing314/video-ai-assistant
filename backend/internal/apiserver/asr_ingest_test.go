package apiserver

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/hibiken/asynq"

	"videoassistant/backend/internal/asr"
	"videoassistant/backend/internal/ingest"
	"videoassistant/backend/internal/tasks"
)

func TestWorkerTranscribesMP4WithoutSubtitles(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg is required for the MP4 fixtures")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe is required for the MP4 fixtures")
	}
	db, files, handler := ingestFixture(t)
	_, token := registerAndLogin(t, handler, map[string]string{"account": "asr-video", "password": "fixture password"})
	var calls atomic.Int32
	var providerFails atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/v1/audio/transcriptions" {
			t.Errorf("unexpected ASR path %s", r.URL.Path)
		}
		if providerFails.Load() {
			http.Error(w, "upstream unavailable", http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, `{"text":"转写样例","language":"zh","segments":[{"start":0.05,"end":0.30,"text":"转写样例"}]}`)
	}))
	defer server.Close()
	client, err := asr.NewClient(server.URL+"/v1", "", "fixture-asr")
	if err != nil {
		t.Fatal(err)
	}
	repo := tasks.NewRepository(testGORM(t, db))
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, tc := range []struct {
		name, audio, asrStatus, text, errorCode string
		embedded, disabled                      bool
		wantCalls                               int32
	}{
		{name: "speech", audio: "sine=frequency=440:duration=0.4", asrStatus: "transcribed", text: "转写样例", wantCalls: 1},
		{name: "silence", audio: "anullsrc=r=16000:cl=mono:d=0.4", asrStatus: "no_speech"},
		{name: "no-audio", asrStatus: "no_audio_track"},
		{name: "no-audio-disabled", disabled: true, asrStatus: "asr_not_configured"},
		{name: "embedded", audio: "sine=frequency=440:duration=0.4", embedded: true, text: "内嵌字幕"},
		{name: "disabled", audio: "sine=frequency=440:duration=0.4", disabled: true, asrStatus: "asr_not_configured"},
		{name: "failed", audio: "sine=frequency=440:duration=0.4", errorCode: "ASR_TRANSCRIPTION_FAILED", wantCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "video.mp4")
			args := []string{"-nostdin", "-v", "error", "-f", "lavfi", "-i", "color=black:s=32x32:d=0.4"}
			if tc.audio != "" {
				args = append(args, "-f", "lavfi", "-i", tc.audio)
			}
			if tc.embedded {
				caption := filepath.Join(dir, "caption.srt")
				if err := os.WriteFile(caption, []byte("1\n00:00:00,050 --> 00:00:00,300\n内嵌字幕\n"), 0600); err != nil {
					t.Fatal(err)
				}
				args = append(args, "-i", caption)
			}
			if tc.audio != "" {
				args = append(args, "-metadata:s:a:0", "language=eng", "-c:a", "aac")
			}
			if tc.embedded {
				args = append(args, "-c:s", "mov_text")
			}
			if output, err := exec.CommandContext(t.Context(), ffmpeg, append(args, "-c:v", "mpeg4", path)...).CombinedOutput(); err != nil {
				t.Fatalf("create video: %v, %s", err, output)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			upload := declareUpload(t, handler, token, "upload-"+tc.name, "video/mp4", data)
			wantStatus(t, putUpload(t, handler, upload, data), 204)
			reply := request(handler, "POST", "/api/v1/videos", token, "confirm-"+tc.name,
				map[string]string{"upload_id": upload.ID, "title": tc.name, "source_kind": "video"})
			wantStatus(t, reply, 202)
			confirmed := readResponse[ingest.Video](t, reply)
			if len(confirmed.TaskIDs) != 1 {
				t.Fatalf("expected one task, got %+v", confirmed)
			}
			if confirmed.Transcript == nil || confirmed.Transcript.Status != "pending" || confirmed.Transcript.SegmentCount != 0 {
				t.Fatalf("expected a pending transcript, got %+v", confirmed.Transcript)
			}
			taskID := confirmed.TaskIDs[0]
			payload, err := json.Marshal(loadDelivery(t, db, taskID))
			if err != nil {
				t.Fatal(err)
			}
			configured := client
			if tc.disabled {
				configured = nil
			}
			worker := tasks.NewWorker(repo, files, logger, ingest.InspectSubtitle, ingest.NewMP4Inspector(ffprobe, ffmpeg, configured))
			before := calls.Load()
			providerFails.Store(tc.errorCode != "")
			for range 2 {
				if err := worker.ProcessTask(t.Context(), asynq.NewTask(tasks.EventType, payload)); err != nil {
					t.Fatal(err)
				}
			}
			if received := calls.Load() - before; received != tc.wantCalls {
				t.Fatalf("ASR called %d times, expected %d", received, tc.wantCalls)
			}
			wantCues := 0
			if tc.text != "" {
				wantCues = 1
			}
			var numCues int
			if err := db.QueryRow(`SELECT COUNT(*) FROM segments s JOIN processing_tasks t ON t.version_id = s.version_id WHERE t.id = ?`, taskID).
				Scan(&numCues); err != nil || numCues != wantCues {
				t.Fatalf("unexpected number of subtitle cues %d, %v", numCues, err)
			}
			videoReply := request(handler, "GET", "/api/v1/videos/"+confirmed.ID, token, "", nil)
			wantStatus(t, videoReply, 200)
			summary := readResponse[ingest.Video](t, videoReply).Transcript
			if summary == nil || summary.VersionID != confirmed.Transcript.VersionID || summary.SegmentCount != wantCues {
				t.Fatalf("unexpected video transcript %+v", summary)
			}
			if tc.errorCode != "" {
				wantTaskStatus(t, handler, "/api/v1/tasks/"+taskID, token, "failed")
				if summary.Status != "failed" || summary.Reason != tc.errorCode {
					t.Fatalf("expected transcript failure %q, got %+v", tc.errorCode, summary)
				}
				return
			}
			wantTaskStatus(t, handler, "/api/v1/tasks/"+taskID, token, "succeeded")
			switch {
			case tc.embedded:
				if summary.Status != "available" || summary.Source != "embedded_subtitle" {
					t.Fatalf("unexpected embedded subtitle summary %+v", summary)
				}
			case tc.asrStatus == "transcribed":
				if summary.Status != "available" || summary.Source != "asr" || summary.Language != "zh" || summary.Model != "fixture-asr" {
					t.Fatalf("unexpected ASR summary %+v", summary)
				}
			default:
				reason := tc.asrStatus
				if tc.audio == "" {
					reason = "no_audio_track"
				}
				if summary.Status != "unavailable" || summary.Reason != reason || summary.Source != "" {
					t.Fatalf("expected unavailable transcript because of %q, got %+v", reason, summary)
				}
			}
			var encoded []byte
			err = db.QueryRow(`SELECT a.metadata FROM artifacts a JOIN processing_tasks t ON t.version_id = a.version_id
				WHERE t.id = ? AND a.kind = 'source_verified' AND a.logical_key = 'original'`, taskID).Scan(&encoded)
			if err != nil {
				t.Fatal(err)
			}
			var metadata struct {
				ASR *tasks.ASRSource
			}
			if err := json.Unmarshal(encoded, &metadata); err != nil {
				t.Fatal(err)
			}
			if tc.asrStatus == "" {
				if metadata.ASR != nil {
					t.Fatalf("expected no ASR metadata, got %s", encoded)
				}
			} else if metadata.ASR == nil || metadata.ASR.Status != tc.asrStatus {
				t.Fatalf("expected ASR status %q, got %s", tc.asrStatus, encoded)
			}
			if tc.text != "" {
				var cue tasks.SubtitleCue
				err := db.QueryRow(`SELECT s.start_ms, s.end_ms, s.content FROM segments s
					JOIN processing_tasks t ON t.version_id = s.version_id
					JOIN artifacts a ON a.id = s.artifact_id AND a.version_id = s.version_id
					WHERE t.id = ? AND a.kind = 'source_verified'`, taskID).Scan(&cue.StartMS, &cue.EndMS, &cue.Text)
				if err != nil || cue != (tasks.SubtitleCue{StartMS: 50, EndMS: 300, Text: tc.text}) {
					t.Fatalf("unexpected subtitle cue %+v, %v", cue, err)
				}
			}
			if tc.asrStatus == "transcribed" {
				record := metadata.ASR
				if record.Model != "fixture-asr" || record.Language != "zh" || record.AudioTrack == nil ||
					record.AudioTrack.Index != 1 || record.AudioTrack.Language != "eng" {
					t.Fatalf("unexpected ASR source: %s", encoded)
				}
			}
		})
	}
}
