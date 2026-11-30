package ingest

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"videoassistant/backend/internal/asr"
	"videoassistant/backend/internal/tasks"
)

func NewMP4Inspector(ffprobe, ffmpeg string, client *asr.Client) func(context.Context, string, []tasks.MediaTrack) tasks.Outcome {
	inspectSubtitles := NewEmbeddedSubtitleInspector(ffprobe, ffmpeg)
	return func(ctx context.Context, path string, tracks []tasks.MediaTrack) tasks.Outcome {
		outcome := inspectSubtitles(ctx, path, tracks)
		if outcome.ErrorCode != "" || len(outcome.SubtitleCues) > 0 {
			return outcome
		}
		if client == nil {
			return tasks.Outcome{ASR: &tasks.ASRSource{Status: "asr_not_configured"}}
		}
		return transcribeMP4Audio(ctx, ffprobe, ffmpeg, path, client)
	}
}

func transcribeMP4Audio(ctx context.Context, ffprobe, ffmpeg, path string, client *asr.Client) tasks.Outcome {
	dir, err := os.MkdirTemp("", "video-asr-*")
	if err != nil {
		return tasks.Outcome{ErrorCode: "ASR_TEMP_STORAGE_FAILED", Retryable: true}
	}
	defer os.Remove(dir)
	wavPath := filepath.Join(dir, "audio.wav")
	audio, err := ExtractTranscriptionAudio(ctx, ffprobe, ffmpeg, path, wavPath)
	switch {
	case errors.Is(err, ErrNoAudioTrack):
		return tasks.Outcome{ASR: &tasks.ASRSource{Status: "no_audio_track"}}
	case ctx.Err() != nil:
		return tasks.Outcome{ErrorCode: "ASR_AUDIO_INTERRUPTED", Retryable: true}
	case err != nil:
		return tasks.Outcome{ErrorCode: "ASR_AUDIO_EXTRACTION_FAILED"}
	}
	defer os.Remove(wavPath)
	wav, err := os.Open(wavPath)
	if err != nil {
		return tasks.Outcome{ErrorCode: "ASR_TEMP_STORAGE_FAILED", Retryable: true}
	}
	defer wav.Close()

	transcript, err := client.Transcribe(ctx, wav)
	if err != nil {
		// 请求可能已被供应商处理，任务失败后由用户决定是否重试。
		return tasks.Outcome{ErrorCode: "ASR_TRANSCRIPTION_FAILED"}
	}
	cues := make([]tasks.SubtitleCue, len(transcript.Segments))
	for i, segment := range transcript.Segments {
		cues[i] = tasks.SubtitleCue{StartMS: segment.StartMS, EndMS: segment.EndMS, Text: segment.Text}
	}
	return tasks.Outcome{
		SubtitleCues: cues,
		ASR: &tasks.ASRSource{Status: transcript.Status, Model: transcript.Model, Language: transcript.Language, Languages: transcript.Languages,
			AudioTrack: &audio.Track},
	}
}
