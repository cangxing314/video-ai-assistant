package ingest

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

var captionLanguages = []string{"zh", "zh-Hans", "zh-CN", "zh-Hant", "zh-TW", "en", "en-US", "en-GB"}

const platformSubtitleHandler = "Video Assistant Platform Captions"

func (d ytDLP) downloadCaptions(ctx context.Context, source, platform, dir string, runtimes []string) string {
	ctx, stop := context.WithTimeout(ctx, 10*time.Second)
	defer stop()
	args := []string{
		"--ignore-config", "--no-plugin-dirs", "--no-cache-dir", "--no-cookies", "--no-cookies-from-browser",
		"--use-extractors", "^" + platform + "$", "--no-playlist", "--playlist-items", "1",
		"--quiet", "--socket-timeout", "5", "--retries", "0", "--fragment-retries", "0",
		"--skip-download", "--write-subs", "--no-write-auto-subs", "--sub-format", "srt/vtt",
		"--sub-langs", strings.Join(captionLanguages, ","), "--output", filepath.Join(dir, "track.%(ext)s"),
	}
	args = append(args, runtimes...)
	cmd := exec.CommandContext(ctx, d.binary, append(args, "--", source)...)
	// Captions are optional. A platform may refuse them even when the video is public.
	_ = cmd.Run()
	return usablePlatformSubtitle(dir)
}

func usablePlatformSubtitle(dir string) string {
	for _, language := range captionLanguages {
		for _, ext := range []string{"srt", "vtt"} {
			caption := filepath.Join(dir, "track."+language+"."+ext)
			info, err := os.Lstat(caption)
			if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > maxExtractedSubtitleBytes {
				continue
			}
			mime := mimeSRT
			if ext == "vtt" {
				mime = mimeVTT
			}
			file, err := os.Open(caption)
			if err != nil {
				continue
			}
			outcome := InspectSubtitle(file, mime)
			_ = file.Close()
			if outcome.ErrorCode == "" && len(outcome.SubtitleCues) > 0 {
				return caption
			}
		}
	}
	return ""
}

func attachPlatformSubtitle(ctx context.Context, ffmpeg, video, caption string, maxBytes int64) {
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < 12*time.Second {
		return
	}
	ctx, stop := context.WithTimeout(ctx, 8*time.Second)
	defer stop()
	output := filepath.Join(filepath.Dir(caption), "captioned.mp4")
	format := "srt"
	if filepath.Ext(caption) == ".vtt" {
		format = "webvtt"
	}
	language := "eng"
	if strings.HasPrefix(filepath.Base(caption), "track.zh") {
		language = "zho"
	}
	cmd := exec.CommandContext(ctx, ffmpeg, "-nostdin", "-v", "error", "-xerror",
		"-protocol_whitelist", "file", "-f", "mov", "-enable_drefs", "0", "-i", video,
		"-protocol_whitelist", "file", "-f", format, "-i", caption,
		"-map", "0:v", "-map", "0:a?", "-map", "1:s:0", "-map", "0:s?",
		"-c", "copy", "-c:s:0", "mov_text", "-disposition:s:0", "default",
		"-metadata:s:s:0", "handler_name="+platformSubtitleHandler, "-metadata:s:s:0", "language="+language,
		"-fs", strconv.FormatInt(maxBytes, 10), "-f", "mp4", output)
	if cmd.Run() != nil {
		return
	}
	if info, err := os.Stat(output); err == nil && info.Size() > 0 && info.Size() < maxBytes {
		// The downloaded MP4 remains available when caption enrichment fails.
		_ = os.Rename(output, video)
	}
}
