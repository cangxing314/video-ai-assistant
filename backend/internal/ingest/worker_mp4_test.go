package ingest

import (
	"path/filepath"
	"testing"

	"videoassistant/backend/internal/tasks"
)

func TestEmbeddedSubtitleInspectorSkipsUnsupportedTracks(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing-ffmpeg")
	inspect := NewEmbeddedSubtitleInspector(missing, missing)
	unsupported := []tasks.MediaTrack{{Index: 1, Codec: "dvd_subtitle", Default: true}}
	if result := inspect(t.Context(), "unused.mp4", unsupported); result.ErrorCode != "" || len(result.SubtitleCues) != 0 {
		t.Fatalf("unsupported track should be skipped, got %+v", result)
	}
	supported := []tasks.MediaTrack{{Index: 1, Codec: "mov_text"}}
	if result := inspect(t.Context(), "unused.mp4", supported); result.ErrorCode != "FFMPEG_UNAVAILABLE" {
		t.Fatalf("expected a missing executable error, got %+v", result)
	}
}
