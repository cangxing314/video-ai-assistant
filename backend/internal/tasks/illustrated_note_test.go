package tasks

import (
	"errors"
	"reflect"
	"testing"

	"videoassistant/backend/internal/frames"
	"videoassistant/backend/internal/transcript"
)

func TestBuildNoteUsesAuthorizedOriginalEvidenceAndStableBlockIDs(t *testing.T) {
	version := "version-a"
	image := frames.Frame{ID: "frame", VersionID: version, TimestampUS: 1_500_321, SHA256: "sha"}
	chapters := []Chapter{
		{ID: "chapter-a", Title: "开头", StartMS: 1000, EndMS: 2100, KeyPoints: []ChapterPoint{{SegmentID: "cue-a", Text: "伪造摘录"}}},
		{ID: "chapter-b", Title: "下一节", StartMS: 2500, EndMS: 3500, KeyPoints: []ChapterPoint{{SegmentID: "cue-b"}}},
	}
	selected := []frames.ChapterSelection{{ChapterID: "chapter-a", Frame: &image}, {ChapterID: "chapter-b", Reason: "near_duplicate"}}
	cues := []transcript.Segment{
		{ID: "cue-a", StartMS: 1000, EndMS: 2000, Text: "原始\n  字幕"},
		{ID: "cue-b", StartMS: 2500, EndMS: 3500, Text: "第二章"},
	}
	note, err := buildNote(version, "Fixture", chapters, selected, cues, []frames.Frame{image}, false)
	if err != nil || len(note.Chapters) != 2 || note.Revision != 1 {
		t.Fatalf("unexpected note: %+v %v", note, err)
	}
	first := note.Chapters[0].Blocks[0]
	if first.Text != "原始 字幕" || first.Evidence.ID != "cue-a" || *first.Evidence.StartMS != 1000 ||
		*note.Chapters[0].Blocks[1].Evidence.TimestampUS != image.TimestampUS || note.Chapters[1].VisualReason != "near_duplicate" {
		t.Fatalf("note lost traceable source information: %+v", note)
	}
	again, _ := buildNote(version, "Fixture", chapters, selected, cues, []frames.Frame{image}, false)
	if !reflect.DeepEqual(again, note) {
		t.Fatal("same note input should keep exact block IDs")
	}
	tampered := image
	tampered.VersionID = "other-version"
	if _, err := buildNote(version, "Fixture", chapters, selected, cues, []frames.Frame{tampered}, false); !errors.Is(err, errNoteEvidenceChanged) {
		t.Fatalf("accepted a frame from another version: %v", err)
	}
	if _, err := buildNote(version, "Fixture", chapters, selected, cues[1:], []frames.Frame{image}, false); !errors.Is(err, errNoteEvidenceChanged) {
		t.Fatalf("accepted a missing subtitle reference: %v", err)
	}
	plain, err := buildNote(version, "Fixture", chapters, nil, cues, nil, true)
	if err != nil || len(plain.Chapters) != 2 || plain.Generator != TextNoteGenerator ||
		len(plain.Chapters[0].Blocks) != 1 || !reflect.DeepEqual(plain.Chapters[0].Blocks[0], first) {
		t.Fatalf("text note did not preserve subtitle evidence: %+v %v", plain, err)
	}
}
