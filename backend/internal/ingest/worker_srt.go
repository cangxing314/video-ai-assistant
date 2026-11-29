package ingest

import (
	"errors"
	"io"
	"unicode/utf8"

	"videoassistant/backend/internal/tasks"
)

func InspectSRT(reader io.Reader) tasks.Outcome {
	cues, err := ParseSRT(reader)
	switch {
	case err == nil:
		result := make([]tasks.SubtitleCue, len(cues))
		for i, cue := range cues {
			if !utf8.ValidString(cue.Text) {
				return tasks.Outcome{ErrorCode: "INVALID_SRT"}
			}
			result[i] = tasks.SubtitleCue{StartMS: cue.StartMS, EndMS: cue.EndMS, Text: cue.Text}
		}
		return tasks.Outcome{SRTCues: result}
	case errors.Is(err, ErrInvalidMedia):
		// 格式有误时，重读同一份文件也不会成功。
		return tasks.Outcome{ErrorCode: "INVALID_SRT"}
	default:
		return tasks.Outcome{ErrorCode: "SOURCE_READ_INTERRUPTED", Retryable: true}
	}
}
