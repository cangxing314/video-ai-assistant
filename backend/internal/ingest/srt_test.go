package ingest

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"videoassistant/backend/internal/tasks"
)

func TestParseSRT(t *testing.T) {
	input := "\uFEFF1\r\n00:00:01,250 --> 00:00:02,000\r\n第一行\r\n第二行\r\n\r\n" +
		"2\r\n00:00:02,000 --> 00:00:05,010\r\n最后一条"
	want := []SubtitleCue{
		{StartMS: 1250, EndMS: 2000, Text: "第一行\n第二行"},
		{StartMS: 2000, EndMS: 5010, Text: "最后一条"},
	}
	got, err := ParseSRT(strings.NewReader(input))
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("ParseSRT() = %+v, %v; want %+v", got, err, want)
	}
}

func TestParseSRTRejectsInvalidBlocks(t *testing.T) {
	for _, input := range []string{
		"",
		"1\n00:00:02,000 --> 00:00:01,000\n时间倒序",
		"1\n00:00:01,000 --> 00:00:02,000",
		"1\n00:00:01,000 --> 00:00:02,000\n正常\n\n2\n坏时间轴\n正文",
	} {
		cues, err := ParseSRT(strings.NewReader(input))
		if !errors.Is(err, ErrInvalidMedia) || cues != nil {
			t.Fatalf("expected no cues and an invalid-media error for %q, got %+v, %v", input, cues, err)
		}
	}
}

func TestInspectSRT(t *testing.T) {
	source := "1\n00:00:00,000 --> 00:00:01,000\n第一条\n\n2\n00:00:01,000 --> 00:00:02,000\n第二条"
	result := InspectSRT(strings.NewReader(source))
	want := []tasks.SubtitleCue{{StartMS: 0, EndMS: 1000, Text: "第一条"}, {StartMS: 1000, EndMS: 2000, Text: "第二条"}}
	if !slices.Equal(result.SubtitleCues, want) || result.ErrorCode != "" {
		t.Fatalf("想读到两条有效字幕，实际结果为 %+v", result)
	}
	result = InspectSRT(strings.NewReader("第一条缺了时间轴"))
	if result.ErrorCode != "INVALID_SRT" || result.Retryable || len(result.SubtitleCues) != 0 {
		t.Fatalf("格式错误应直接失败，实际结果为 %+v", result)
	}
}
