package ingest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"

	"videoassistant/backend/internal/storage"
	"videoassistant/backend/internal/tasks"
)

const transcriptionSampleRate = 16000
const transcriptionChannels = 1
const transcriptionCodec = "pcm_s16le"

var ErrNoAudioTrack = errors.New("MP4 contains no audio track")

type TranscriptionAudio struct {
	Output     string           `json:"output"`
	Track      tasks.MediaTrack `json:"track"`
	SampleRate int              `json:"sample_rate"`
	Channels   int              `json:"channels"`
	Codec      string           `json:"codec"`
}

func ExtractTranscriptionAudio(ctx context.Context, ffprobe, ffmpeg, input, output string) (TranscriptionAudio, error) {
	metadata, err := probeVideo(ctx, ffprobe, input)
	if err != nil {
		return TranscriptionAudio{}, err
	}
	if len(metadata.AudioTracks) == 0 {
		return TranscriptionAudio{}, ErrNoAudioTrack
	}
	track := metadata.AudioTracks[0]
	for _, candidate := range metadata.AudioTracks {
		if candidate.Default {
			track = candidate
			break
		}
	}

	file, err := os.CreateTemp(filepath.Dir(output), ".audio-*.wav")
	if err != nil {
		return TranscriptionAudio{}, err
	}
	defer os.Remove(file.Name())
	if err := file.Close(); err != nil {
		return TranscriptionAudio{}, err
	}
	// 输出从视频时间轴的零点开始，音轨晚于画面时在开头补静音。
	filter := fmt.Sprintf("aresample=%d:async=1:first_pts=0", transcriptionSampleRate)
	duration := fmt.Sprintf("%d.%03d", metadata.DurationMS/1000, metadata.DurationMS%1000)
	command := exec.CommandContext(ctx, ffmpeg, "-nostdin", "-v", "error", "-xerror", "-abort_on", "empty_output",
		"-protocol_whitelist", "file", "-f", "mov", "-enable_drefs", "0", "-i", input,
		"-map", "0:"+strconv.Itoa(track.Index), "-map_metadata", "-1", "-af", filter,
		"-ac", strconv.Itoa(transcriptionChannels), "-c:a", transcriptionCodec, "-t", duration, "-f", "wav", "-y", file.Name())
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return TranscriptionAudio{}, fmt.Errorf("extract audio track %d: %w", track.Index, err)
	}
	if err := ctx.Err(); err != nil {
		return TranscriptionAudio{}, err
	}
	// 转换成功才用最终文件名发布。目标已存在时保留原文件；硬链接不可用时 PublishExclusive 会退化为复制。
	if err := storage.PublishExclusive(file.Name(), output); err != nil {
		return TranscriptionAudio{}, fmt.Errorf("save WAV: %w", err)
	}
	return TranscriptionAudio{
		Output: output, Track: track, SampleRate: transcriptionSampleRate, Channels: transcriptionChannels, Codec: transcriptionCodec,
	}, nil
}
