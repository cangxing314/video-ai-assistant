package ingest

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSubtitleProbe(t *testing.T) {
	cases := []struct {
		name, mime, body string
		duration         int64
	}{
		{"SRT duration includes the last cue", mimeSRT, "1\n00:00:00,000 --> 00:00:01,200\na\n2\n00:00:01,200 --> 00:00:02,500\nb\n", 2500},
		{"VTT accepts short and long timestamps", mimeVTT, "\uFEFFWEBVTT\n\n00:01.000 --> 00:01:00.000 align:start\ncaption\n", 60000},
		{"VTT requires the header", mimeVTT, "00:01.000 --> 00:02.000\ncaption\n", 0},
		{"reversed cue fails", mimeSRT, "1\n00:00:02,000 --> 00:00:01,000\na\n", 0},
	}
	for _, item := range cases {
		t.Run(item.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "caption")
			if err := os.WriteFile(path, []byte(item.body), 0600); err != nil {
				t.Fatal(err)
			}
			duration, err := probeSubtitle(path, item.mime)
			if item.duration == 0 {
				if !errors.Is(err, ErrInvalidMedia) {
					t.Fatalf("expected invalid media, got %v", err)
				}
				return
			}
			if err != nil || duration != item.duration {
				t.Fatalf("duration %d, want %d: %v", duration, item.duration, err)
			}
		})
	}
}

func TestVideoMetadataRejectsCoverArtWithoutVideo(t *testing.T) {
	data := []byte(`{
		"format": {"duration": "2.000000"},
		"streams": [
			{"index": 0, "codec_type": "audio"},
			{"index": 1, "codec_type": "video", "disposition": {"attached_pic": 1}}
		]
	}`)
	if _, err := decodeVideoMetadata(data); !errors.Is(err, ErrInvalidMedia) {
		t.Fatalf("expected an audio file with cover art to be rejected, got %v", err)
	}
}
