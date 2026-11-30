package ingest

import (
	"errors"
	"io"
	"unicode/utf8"

	"videoassistant/backend/internal/tasks"
)

func InspectSRT(reader io.Reader) tasks.Outcome {
	return inspectSubtitle(reader, ParseSRT, "INVALID_SRT")
}

func InspectSubtitle(reader io.Reader, mime string) tasks.Outcome {
	switch mime {
	case mimeSRT:
		return InspectSRT(reader)
	case mimeVTT:
		return inspectSubtitle(reader, ParseVTT, "INVALID_VTT")
	default:
		return tasks.Outcome{ErrorCode: "UNSUPPORTED_SUBTITLE_FORMAT"}
	}
}

func inspectSubtitle(reader io.Reader, parse func(io.Reader) ([]SubtitleCue, error), invalidCode string) tasks.Outcome {
	cues, err := parse(reader)
	switch {
	case err == nil:
		result := make([]tasks.SubtitleCue, len(cues))
		for i, cue := range cues {
			if !utf8.ValidString(cue.Text) {
				return tasks.Outcome{ErrorCode: invalidCode}
			}
			result[i] = tasks.SubtitleCue{StartMS: cue.StartMS, EndMS: cue.EndMS, Text: cue.Text}
		}
		return tasks.Outcome{SubtitleCues: result}
	case errors.Is(err, ErrInvalidMedia):
		// 格式有误时，重读同一份文件也不会成功。
		return tasks.Outcome{ErrorCode: invalidCode}
	default:
		return tasks.Outcome{ErrorCode: "SOURCE_READ_INTERRUPTED", Retryable: true}
	}
}
