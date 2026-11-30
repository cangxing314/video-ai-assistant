package asr

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTranscribeSendsWAVAndReadsTimestampedSegments(t *testing.T) {
	wav := fixtureWAV(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/audio/transcriptions" ||
			r.Header.Get("Authorization") != "Bearer test-asr-key" {
			t.Errorf("unexpected %s request to %s", r.Method, r.URL.Path)
		}
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Error(err)
			http.Error(w, "invalid multipart", http.StatusBadRequest)
			return
		}
		if r.FormValue("model") != "fixture-model" || r.FormValue("response_format") != "verbose_json" ||
			r.FormValue("timestamp_granularities[]") != "segment" {
			t.Error("request is missing timestamped transcription settings")
		}
		file, info, err := r.FormFile("file")
		if err != nil {
			t.Error(err)
			http.Error(w, "missing WAV", http.StatusBadRequest)
			return
		}
		defer file.Close()
		sent, err := io.ReadAll(file)
		if err != nil || info.Filename != "audio.wav" || !bytes.Equal(sent, wav) {
			t.Errorf("unexpected uploaded WAV %q (%d bytes, %v)", info.Filename, len(sent), err)
		}
		io.WriteString(w, `{"text":"字幕能对回原片。","language":"chinese","duration":2,
			"segments":[{"start":0.0515,"end":0.825,"text":" 字幕 "},{"start":0.825,"end":2.0,"text":"能对回原片。"}]}`)
	}))
	defer server.Close()
	client, err := NewClient(server.URL+"/v1/", "test-asr-key", "fixture-model")
	if err != nil {
		t.Fatal(err)
	}
	result, err := client.Transcribe(t.Context(), bytes.NewReader(wav))
	want := []Segment{{StartMS: 52, EndMS: 825, Text: "字幕"}, {StartMS: 825, EndMS: 2000, Text: "能对回原片。"}}
	if err != nil || result.Status != "transcribed" || result.Model != "fixture-model" || result.Language != "chinese" ||
		result.DurationMS != 2000 || !slices.Equal(result.Segments, want) {
		t.Fatalf("unexpected transcript %+v, %v", result, err)
	}
}

func TestTranscribeSeparatesSilenceFromInvalidInputAndEmptyResponse(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		io.WriteString(w, `{"text":" ","language":"english","segments":[]}`)
	}))
	defer server.Close()
	client, err := NewClient(server.URL, "", "fixture-model")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Transcribe(t.Context(), strings.NewReader("not a WAV")); !errors.Is(err, errInvalidWAV) {
		t.Fatalf("expected invalid WAV, got %v", err)
	}
	silence, err := client.Transcribe(t.Context(), bytes.NewReader(fixtureWAV(false)))
	if err != nil || silence.Status != "no_speech" || silence.DurationMS != 2000 || silence.Segments == nil ||
		len(silence.Segments) != 0 || calls.Load() != 0 {
		t.Fatalf("silence should be handled locally, got %+v, %v", silence, err)
	}
	empty, err := client.Transcribe(t.Context(), bytes.NewReader(fixtureWAV(true)))
	if err != nil || empty.Status != "no_speech" || empty.Language != "" || len(empty.Segments) != 0 || calls.Load() != 1 {
		t.Fatalf("unexpected empty result: %+v, %v", empty, err)
	}
}

func TestASRRejectsIncompleteTranscripts(t *testing.T) {
	for _, tc := range []struct{ label, reply, errorText string }{
		{"missing text field", `{}`, "valid transcription"},
		{"missing timestamps", `{"text":"hello"}`, "without timestamped segments"},
		{"missing start", `{"text":"hello","segments":[{"end":0.8,"text":"hello"}]}`, "invalid ASR timing"},
		{"beyond duration", `{"text":"hello","segments":[{"start":0.2,"end":2.25,"text":"hello"}]}`, "invalid ASR timing"},
		{"out of order", `{"text":"hello","segments":[{"start":0.3,"end":0.8,"text":"h"},{"start":0.1,"end":0.3,"text":"ello"}]}`, "invalid ASR timing"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			_, err := readTranscript(strings.NewReader(tc.reply), Transcript{Status: "no_speech", DurationMS: 2000})
			if err == nil || !strings.Contains(err.Error(), tc.errorText) {
				t.Fatalf("want %q, got %v", tc.errorText, err)
			}
		})
	}
}

func fixtureWAV(sound bool) []byte {
	const samples = 16000 * 2
	wav := make([]byte, 44+samples*2)
	copy(wav[:4], "RIFF")
	binary.LittleEndian.PutUint32(wav[4:8], uint32(len(wav)-8))
	copy(wav[8:16], "WAVEfmt ")
	binary.LittleEndian.PutUint32(wav[16:20], 16)
	binary.LittleEndian.PutUint16(wav[20:22], 1)
	binary.LittleEndian.PutUint16(wav[22:24], 1)
	binary.LittleEndian.PutUint32(wav[24:28], 16000)
	binary.LittleEndian.PutUint32(wav[28:32], 32000)
	binary.LittleEndian.PutUint16(wav[32:34], 2)
	binary.LittleEndian.PutUint16(wav[34:36], 16)
	copy(wav[36:40], "data")
	binary.LittleEndian.PutUint32(wav[40:44], samples*2)
	if sound {
		wav[44] = 1
	}
	return wav
}
