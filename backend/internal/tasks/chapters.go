package tasks

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"videoassistant/backend/internal/idempotency"
	"videoassistant/backend/internal/transcript"
)

const (
	StageChapters    = "chapters"
	ChapterGenerator = "transcript-outline/v1"
)

type ChapterOutline struct {
	VersionID string    `json:"version_id"`
	Generator string    `json:"generator"`
	Items     []Chapter `json:"items"`
}

type Chapter struct {
	ID        string         `json:"id"`
	Title     string         `json:"title"`
	StartMS   int64          `json:"start_ms"`
	EndMS     int64          `json:"end_ms"`
	KeyPoints []ChapterPoint `json:"key_points"`
}

type ChapterPoint struct {
	SegmentID string `json:"segment_id"`
	Text      string `json:"text"`
}

func scheduleChapters(tx *gorm.DB, owner, version string, plan *ProcessingPlan) error {
	if !hasStage(plan, StageChapters) {
		return nil
	}
	var eligible bool
	err := tx.Raw(`SELECT EXISTS (SELECT 1 FROM segments WHERE version_id = ? AND modality = ?)
		AND NOT EXISTS (SELECT 1 FROM processing_tasks WHERE version_id = ? AND owner_id = ? AND stage = ?)`,
		version, transcript.Modality, version, owner, StageChapters).Row().Scan(&eligible)
	if err != nil || !eligible {
		return err
	}
	return enqueueStage(tx, owner, version, StageChapters, idempotency.Digest([]byte("chapters/"+ChapterGenerator)))
}

func finishChapters(ctx context.Context, tx *gorm.DB, task taskRow, now time.Time) error {
	segments, err := transcript.ReadSegments(ctx, tx.Statement.ConnPool, task.OwnerID, task.VersionID)
	if errors.Is(err, transcript.ErrNoTranscript) {
		return finishFailed(tx, task, now, Outcome{ErrorCode: "CHAPTER_TRANSCRIPT_UNAVAILABLE"})
	}
	if err != nil {
		return err
	}
	chapters := buildChapters(segments)
	if len(chapters) == 0 {
		return finishFailed(tx, task, now, Outcome{ErrorCode: "CHAPTER_TRANSCRIPT_UNAVAILABLE"})
	}
	if err := tx.Exec(`INSERT INTO video_chapter_outlines (version_id, generator, items) VALUES (?, ?, ?)`,
		task.VersionID, ChapterGenerator, string(marshalJSON(chapters))).Error; err != nil {
		return err
	}
	if err := finishSucceeded(tx, task, now); err != nil {
		return err
	}
	plan, err := readVersionPlan(tx, task.VersionID)
	if err != nil {
		return err
	}
	return scheduleNoteAfterChapters(tx, task.OwnerID, task.VersionID, plan)
}

// Input is a private copy of the immutable version transcript. The chapter
// boundaries follow source time while evidence keeps its original identity.
func buildChapters(segments []transcript.Segment) []Chapter {
	slices.SortStableFunc(segments, func(a, b transcript.Segment) int {
		switch {
		case a.StartMS < b.StartMS:
			return -1
		case a.StartMS > b.StartMS:
			return 1
		default:
			return 0
		}
	})
	cues := segments[:0]
	for _, segment := range segments {
		segment.Text = strings.Join(strings.Fields(segment.Text), " ")
		if segment.Text != "" && segment.StartMS >= 0 && segment.EndMS > segment.StartMS {
			cues = append(cues, segment)
		}
	}
	if len(cues) == 0 {
		return nil
	}
	const targetMS, silenceMS = 90000, 20000
	var chapters []Chapter
	first, end := 0, cues[0].EndMS
	for i, cue := range cues[1:] {
		if cue.StartMS >= end && (cue.StartMS-cues[first].StartMS >= targetMS || cue.StartMS-end >= silenceMS) {
			chapters = append(chapters, chapterFromCues(cues[first:i+1], end))
			first = i + 1
		}
		end = max(end, cue.EndMS)
	}
	return append(chapters, chapterFromCues(cues[first:], end))
}

func chapterFromCues(cues []transcript.Segment, end int64) Chapter {
	first := cues[0]
	chapter := Chapter{
		ID:    uuid.NewSHA1(uuid.NameSpaceOID, []byte(ChapterGenerator+"/"+first.ID)).String(),
		Title: excerpt(first.Text, 42), StartMS: first.StartMS, EndMS: end,
	}
	for _, idx := range []int{0, len(cues) / 2, len(cues) - 1} {
		cue := cues[idx]
		text := excerpt(cue.Text, 160)
		if !slices.ContainsFunc(chapter.KeyPoints, func(point ChapterPoint) bool { return point.Text == text }) {
			chapter.KeyPoints = append(chapter.KeyPoints, ChapterPoint{SegmentID: cue.ID, Text: text})
		}
	}
	return chapter
}

func excerpt(text string, size int) string {
	runes := []rune(text)
	if len(runes) > size {
		return string(runes[:size-1]) + "…"
	}
	return text
}
