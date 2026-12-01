package tasks

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"videoassistant/backend/internal/transcript"
)

func TestChapterOutlineUsesSourceTimeAndEvidence(t *testing.T) {
	long := strings.Repeat("学", 165)
	segments := []transcript.Segment{
		{ID: "late", StartMS: 125000, EndMS: 128000, Text: "最后的讨论"},
		{ID: "start", StartMS: 1200, EndMS: 6000, Text: "  第一段\n  介绍   "},
		{ID: "overlap", StartMS: 4800, EndMS: 21000, Text: long},
		{ID: "blank", StartMS: 90000, EndMS: 100000, Text: " \n "},
		{ID: "middle", StartMS: 53000, EndMS: 57000, Text: "第二部分"},
	}
	chapters := buildChapters(append([]transcript.Segment(nil), segments...))
	if len(chapters) != 3 {
		t.Fatalf("expected three nonoverlapping chapters, got %+v", chapters)
	}
	first := chapters[0]
	if first.StartMS != 1200 || first.EndMS != 21000 || first.Title != "第一段 介绍" ||
		len(first.KeyPoints) != 2 || first.KeyPoints[0].SegmentID != "start" || first.KeyPoints[1].SegmentID != "overlap" ||
		utf8.RuneCountInString(first.KeyPoints[1].Text) != 160 {
		t.Fatalf("unexpected first chapter: %+v", first)
	}
	if second := chapters[1]; second.StartMS != 53000 || second.EndMS != 57000 || len(second.KeyPoints) != 1 {
		t.Fatalf("unexpected second chapter: %+v", second)
	}
	if again := buildChapters(segments); !reflect.DeepEqual(again, chapters) {
		t.Fatal("same source must produce the same outline and chapter IDs")
	}
}
