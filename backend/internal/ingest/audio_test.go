package ingest

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestExtractTranscriptionAudio(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("FFmpeg is needed to create and convert the MP4 fixture")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe is needed to verify the MP4 and WAV")
	}
	dir := t.TempDir()
	input, output := filepath.Join(dir, "two tracks.mp4"), filepath.Join(dir, "transcription.wav")
	fixture := exec.CommandContext(t.Context(), ffmpeg, "-nostdin", "-v", "error",
		"-f", "lavfi", "-i", "color=black:s=32x32:d=0.8", "-f", "lavfi", "-i", "sine=frequency=440:duration=0.8",
		"-itsoffset", "0.2", "-f", "lavfi", "-i", "sine=frequency=880:duration=0.5",
		"-map", "0:v:0", "-map", "1:a:0", "-map", "2:a:0", "-c:v", "mpeg4", "-c:a", "aac",
		"-disposition:a:0", "0", "-disposition:a:1", "default", "-metadata:s:a:1", "language=zho", input)
	if data, err := fixture.CombinedOutput(); err != nil {
		t.Fatalf("create MP4 with two audio tracks: %v, %s", err, data)
	}

	audio, err := ExtractTranscriptionAudio(t.Context(), ffprobe, ffmpeg, input, output)
	if err != nil || audio.Output != output || audio.Track.Index != 2 || !audio.Track.Default || audio.Track.Language != "zho" {
		t.Fatalf("extraction result = %+v, %v", audio, err)
	}
	probe := exec.CommandContext(t.Context(), ffprobe, "-v", "error", "-show_entries",
		"stream=codec_name,sample_rate,channels:format=format_name", "-of", "json", output)
	data, err := probe.Output()
	if err != nil {
		t.Fatalf("probe WAV: %v", err)
	}
	var wav struct {
		Format struct {
			Name string `json:"format_name"`
		}
		Streams []struct {
			Codec      string `json:"codec_name"`
			SampleRate string `json:"sample_rate"`
			Channels   int
		}
	}
	if err := json.Unmarshal(data, &wav); err != nil || wav.Format.Name != "wav" || len(wav.Streams) != 1 ||
		wav.Streams[0].Codec != "pcm_s16le" || wav.Streams[0].SampleRate != "16000" || wav.Streams[0].Channels != 1 {
		t.Fatalf("unexpected WAV format: %s, %v", data, err)
	}
	pcm := exec.CommandContext(t.Context(), ffmpeg, "-nostdin", "-v", "error", "-i", output,
		"-c:a", "copy", "-f", "s16le", "pipe:1")
	samples, err := pcm.Output()
	const first100MS = 1600 * 2
	if err != nil || len(samples) <= first100MS || !bytes.Equal(samples[:first100MS], make([]byte, first100MS)) ||
		bytes.Equal(samples[first100MS:], make([]byte, len(samples)-first100MS)) {
		t.Fatalf("expected a silent lead-in followed by audio, byte count %d, %v", len(samples), err)
	}

	t.Run("preserves existing output", func(t *testing.T) {
		original := []byte("existing output")
		if err := os.WriteFile(output, original, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := ExtractTranscriptionAudio(t.Context(), ffprobe, ffmpeg, input, output); !errors.Is(err, os.ErrExist) {
			t.Fatalf("expected existing output error, got %v", err)
		}
		data, err := os.ReadFile(output)
		if err != nil || !bytes.Equal(data, original) {
			t.Fatalf("existing output was changed: %q, %v", data, err)
		}
	})

	t.Run("reports missing audio track", func(t *testing.T) {
		silent := filepath.Join(dir, "video-only.mp4")
		strip := exec.CommandContext(t.Context(), ffmpeg, "-nostdin", "-v", "error", "-i", input,
			"-map", "0:v:0", "-c", "copy", silent)
		if data, err := strip.CombinedOutput(); err != nil {
			t.Fatalf("create video-only MP4: %v, %s", err, data)
		}
		target := filepath.Join(dir, "missing-audio.wav")
		if _, err := ExtractTranscriptionAudio(t.Context(), ffprobe, ffmpeg, silent, target); !errors.Is(err, ErrNoAudioTrack) {
			t.Fatalf("expected no-audio error, got %v", err)
		}
		if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected no WAV output, got %v", err)
		}
	})
}
