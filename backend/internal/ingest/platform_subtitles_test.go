package ingest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlatformSubtitleUsesPreferredValidTrackAndBypassesASR(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is required")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe is required")
	}
	dir := t.TempDir()
	video := filepath.Join(dir, "video.mp4")
	cmd := exec.CommandContext(t.Context(), ffmpeg, "-nostdin", "-v", "error", "-f", "lavfi",
		"-i", "color=c=blue:s=160x90:r=10:d=2", "-c:v", "libx264", "-threads", "1", video)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build video fixture: %v %s", err, output)
	}
	for name, body := range map[string]string{
		"track.zh.srt":    "invalid track",
		"track.zh-CN.vtt": "WEBVTT\n\n00:00:00.200 --> 00:00:01.200\n合成平台字幕\n",
		"track.en.srt":    "1\n00:00:00,100 --> 00:00:01,000\nEnglish fallback\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	caption := usablePlatformSubtitle(dir)
	if filepath.Base(caption) != "track.zh-CN.vtt" {
		t.Fatalf("unexpected platform subtitle: %q", caption)
	}
	attachPlatformSubtitle(t.Context(), ffmpeg, video, caption, 5<<20)
	outcome := NewMP4Inspector("ffprobe", ffmpeg, nil)(t.Context(), video, nil)
	if outcome.ErrorCode != "" || outcome.ASR != nil || outcome.EmbeddedSubtitle == nil || !outcome.EmbeddedSubtitle.PlatformSubtitle ||
		len(outcome.SubtitleCues) != 1 ||
		!strings.Contains(outcome.SubtitleCues[0].Text, "合成平台字幕") {
		t.Fatalf("platform caption should bypass ASR: %+v", outcome)
	}
}
