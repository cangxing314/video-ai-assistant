package ingest

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestParseVTTKeepsTimesAndPlainText(t *testing.T) {
	source := "\uFEFFWEBVTT Demo\nLanguage: zh\n\n" +
		"STYLE\n::cue { color: white; }\n\nREGION\nid:bottom\n\nNOTE comment\nIgnore this line\n\n" +
		"intro\n00:01.250 --> 00:04.000 region:bottom\n<v Speaker><c.highlight>第一行</c></v> &amp; &lt;内容&gt;\n<00:02.000>第二行\n\n" +
		"00:00:03.500 --> 00:00:06.200 align:start\n<i>下一条</i>"
	want := []SubtitleCue{
		{StartMS: 1250, EndMS: 4000, Text: "第一行 & <内容>\n第二行"},
		{StartMS: 3500, EndMS: 6200, Text: "下一条"},
	}
	for _, ending := range []string{"\n", "\r\n", "\r"} {
		got, err := ParseVTT(strings.NewReader(strings.ReplaceAll(source, "\n", ending)))
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("line ending %q: got %+v, %v", ending, got, err)
		}
	}
}

func TestParseVTTRejectsIncompleteCaptions(t *testing.T) {
	for _, item := range []struct{ name, source string }{
		{"missing header", "00:01.000 --> 00:02.000\n正文"},
		{"only comments", "WEBVTT\n\nNOTE test\nNothing to store"},
		{"only markup", "WEBVTT\n\n00:01.000 --> 00:02.000\n<i></i>"},
		{"reversed second cue", "WEBVTT\n\n00:01.000 --> 00:02.000\n正文\n\n00:03.000 --> 00:02.000\n错误"},
		{"invalid encoding", "WEBVTT\n\n00:01.000 --> 00:02.000\n\xff"},
	} {
		t.Run(item.name, func(t *testing.T) {
			if cues, err := ParseVTT(strings.NewReader(item.source)); !errors.Is(err, ErrInvalidMedia) || len(cues) != 0 {
				t.Fatalf("expected invalid media with no cues, got %+v, %v", cues, err)
			}
			outcome := InspectSubtitle(strings.NewReader(item.source), "text/vtt")
			if outcome.ErrorCode != "INVALID_VTT" || outcome.Retryable || len(outcome.SubtitleCues) != 0 {
				t.Fatalf("unexpected task result %+v", outcome)
			}
		})
	}
}
