package ingest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"time"

	"videoassistant/backend/internal/tasks"
)

const maxExtractedSubtitleBytes = 10 << 20

var errExtractedSubtitleTooLarge = errors.New("extracted subtitles exceed the size limit")

func NewEmbeddedSubtitleInspector(ffprobe, ffmpeg string) func(context.Context, string, []tasks.MediaTrack) tasks.Outcome {
	return func(ctx context.Context, path string, tracks []tasks.MediaTrack) tasks.Outcome {
		if tracks == nil {
			// 旧上传没有轨道清单，从同一份已校验的源文件补读一次。
			metadata, err := probeVideo(ctx, ffprobe, path)
			if err != nil {
				if errors.Is(err, ErrInvalidMedia) {
					return tasks.Outcome{ErrorCode: "INVALID_MEDIA"}
				}
				return tasks.Outcome{ErrorCode: "MEDIA_PROBE_FAILED", Retryable: true}
			}
			tracks = metadata.SubtitleTracks
		}
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		for _, track := range preferredTextTracks(tracks) {
			data, err := extractSubtitleTrack(ctx, ffmpeg, path, track.Index)
			switch {
			case ctx.Err() != nil:
				return tasks.Outcome{ErrorCode: "SUBTITLE_EXTRACTION_INTERRUPTED", Retryable: true}
			case errors.Is(err, errExtractedSubtitleTooLarge):
				return tasks.Outcome{ErrorCode: "SUBTITLE_OUTPUT_TOO_LARGE"}
			case errors.Is(err, exec.ErrNotFound), errors.Is(err, os.ErrNotExist):
				return tasks.Outcome{ErrorCode: "FFMPEG_UNAVAILABLE"}
			case err != nil:
				return tasks.Outcome{ErrorCode: "SUBTITLE_EXTRACTION_FAILED"}
			}
			if len(bytes.TrimSpace(data)) == 0 {
				continue
			}
			outcome := InspectSRT(bytes.NewReader(data))
			if outcome.ErrorCode != "" {
				return tasks.Outcome{ErrorCode: "INVALID_EMBEDDED_SUBTITLE"}
			}
			outcome.EmbeddedSubtitle = &track
			return outcome
		}
		return tasks.Outcome{}
	}
}

func preferredTextTracks(tracks []tasks.MediaTrack) []tasks.MediaTrack {
	preferred := slices.DeleteFunc(slices.Clone(tracks), func(track tasks.MediaTrack) bool {
		return track.Codec != "mov_text" || track.Index < 0
	})
	slices.SortStableFunc(preferred, func(a, b tasks.MediaTrack) int {
		switch {
		case a.Default == b.Default:
			return 0
		case a.Default:
			return -1
		default:
			return 1
		}
	})
	return preferred
}

func extractSubtitleTrack(ctx context.Context, executable, path string, index int) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, "-nostdin", "-v", "error", "-xerror",
		"-protocol_whitelist", "file", "-f", "mov", "-enable_drefs", "0", "-i", path,
		"-map", "0:"+strconv.Itoa(index), "-c:s", "srt", "-f", "srt", "pipe:1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(stdout, maxExtractedSubtitleBytes+1))
	if err != nil || len(data) > maxExtractedSubtitleBytes {
		// 停掉仍在写管道的进程，再等待退出。
		cancel()
		_ = cmd.Wait()
		if err != nil {
			return nil, err
		}
		return nil, errExtractedSubtitleTooLarge
	}
	if err := cmd.Wait(); err != nil {
		return nil, err
	}
	return data, nil
}
