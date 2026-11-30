package asr

import (
	"bytes"
	"encoding/binary"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTranscribeSplitsLongAudioAndPreservesOffsets(t *testing.T) {
	const tailMS = 1200
	const pcmSize = 2*chunkPCMBytes + tailMS*pcmBytesPerMS
	wav := make([]byte, wavHeaderSize+pcmSize)
	copy(wav[:wavHeaderSize], fixtureWAV(false)[:wavHeaderSize])
	binary.LittleEndian.PutUint32(wav[4:8], uint32(len(wav)-8))
	binary.LittleEndian.PutUint32(wav[40:44], pcmSize)
	pcm := wav[wavHeaderSize:]
	pcm[0], pcm[chunkPCMBytes-2] = 11, 12
	pcm[2*chunkPCMBytes], pcm[pcmSize-2] = 21, 22
	// 中段静音跳过供应商，但后面片段的时间仍保留这十分钟。
	wantSegments := []Segment{
		{StartMS: 100, EndMS: 500, Text: "first"},
		{StartMS: 1200100, EndMS: 1200500, Text: "最后一段"},
	}
	for _, name := range []string{"success", "last chunk fails"} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				defer r.Body.Close()
				call := calls.Add(1)
				if err := r.ParseMultipartForm(maxWAVBytes); err != nil {
					t.Errorf("parse chunk form: %v", err)
					http.Error(w, "invalid multipart", http.StatusBadRequest)
					return
				}
				file, _, err := r.FormFile("file")
				if err != nil {
					t.Error(err)
					http.Error(w, "missing file", http.StatusBadRequest)
					return
				}
				defer file.Close()
				body, err := io.ReadAll(file)
				if err != nil || len(body) > maxWAVBytes || len(body) < wavHeaderSize {
					t.Errorf("unexpected chunk upload %d bytes, %v", len(body), err)
					http.Error(w, "invalid chunk", http.StatusBadRequest)
					return
				}
				size := int(binary.LittleEndian.Uint32(body[40:44]))
				if len(body) != wavHeaderSize+size || string(body[:4]) != "RIFF" ||
					binary.LittleEndian.Uint32(body[4:8]) != uint32(len(body)-8) {
					t.Errorf("invalid WAV header for chunk %d", call)
				}
				switch call {
				case 1:
					if !bytes.Equal(body[wavHeaderSize:], pcm[:chunkPCMBytes]) {
						t.Error("first request did not contain the first ten minutes")
					}
					_, _ = io.WriteString(w, `{"text":"first","language":"en","segments":[{"start":0.1,"end":0.5,"text":"first"}]}`)
				case 2:
					if !bytes.Equal(body[wavHeaderSize:], pcm[2*chunkPCMBytes:]) {
						t.Error("second request did not contain just the final non-silent chunk")
					}
					if name == "last chunk fails" {
						http.Error(w, "fixture failure", http.StatusServiceUnavailable)
						return
					}
					_, _ = io.WriteString(w, `{"text":"最后一段","language":"zh","segments":[{"start":0.1,"end":0.5,"text":"最后一段"}]}`)
				default:
					t.Error("unexpected extra request")
					http.Error(w, "unexpected call", http.StatusBadRequest)
				}
			}))
			defer server.Close()
			client, err := NewClient(server.URL, "", "fixture-asr")
			if err != nil {
				t.Fatal(err)
			}
			result, err := client.Transcribe(t.Context(), bytes.NewReader(wav))
			if calls.Load() != 2 {
				t.Fatalf("expected only two non-silent requests, got %d", calls.Load())
			}
			if name == "last chunk fails" {
				if err == nil || !strings.Contains(err.Error(), "at 1200000 ms") || result.Status != "" || len(result.Segments) != 0 {
					t.Fatalf("failure should discard the partial transcript, got %+v, %v", result, err)
				}
				return
			}
			if err != nil || result.Status != "transcribed" || result.DurationMS != 1200000+tailMS ||
				result.Language != "" || !slices.Equal(result.Languages, []string{"en", "zh"}) ||
				!slices.Equal(result.Segments, wantSegments) {
				t.Fatalf("unexpected transcript %+v, %v", result, err)
			}
		})
	}
}
