package tasks

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"gorm.io/gorm"

	"videoassistant/backend/internal/frames"
	"videoassistant/backend/internal/idempotency"
)

const StageVisualEvidence = "collect_visual_evidence"

type chapterFrameDraft struct {
	chapterID string
	image     *frames.Prepared
	reason    string
}

func scheduleVisualEvidence(tx *gorm.DB, owner, version string, plan *ProcessingPlan) error {
	if !hasStage(plan, StageVisualEvidence) {
		return nil
	}
	var eligible bool
	err := tx.Raw(`SELECT EXISTS (
		SELECT 1 FROM video_chapter_outlines c
		JOIN video_version_sources s ON s.version_id = c.version_id
		JOIN upload_intents i ON i.id = s.upload_id AND i.owner_id = s.owner_id AND i.confirmed_video_id = s.video_id
		WHERE c.version_id = ? AND s.owner_id = ? AND i.content_type = 'video/mp4' AND i.source_object_key IS NOT NULL
	) AND NOT EXISTS (SELECT 1 FROM processing_tasks WHERE version_id = ? AND stage = ?)`, version, owner, version, StageVisualEvidence).
		Row().Scan(&eligible)
	if err != nil || !eligible {
		return err
	}
	return enqueueStage(tx, owner, version, StageVisualEvidence, idempotency.Digest([]byte(frames.SelectionGenerator)))
}

func (w *Worker) processVisualEvidence(ctx context.Context, attempt Attempt) Outcome {
	if attempt.ContentType != "video/mp4" || attempt.SourceKey == "" || attempt.DurationMS == nil {
		return Outcome{ErrorCode: "CHAPTER_VIDEO_REQUIRED"}
	}
	digest, err := hex.DecodeString(attempt.Digest)
	if err != nil || len(digest) != 32 || attempt.Size <= 0 {
		return Outcome{ErrorCode: "INVALID_SOURCE_BINDING"}
	}
	if err := w.files.VerifySource(ctx, attempt.SourceKey, attempt.Size, digest); err != nil {
		return Outcome{ErrorCode: "CHAPTER_SOURCE_UNAVAILABLE"}
	}
	outline, err := readChapterItems(w.repo.db.WithContext(ctx), attempt.VersionID)
	if err != nil || len(outline) == 0 {
		return Outcome{ErrorCode: "CHAPTER_OUTLINE_UNAVAILABLE"}
	}
	file, err := w.files.OpenSource(attempt.SourceKey)
	if err != nil {
		return Outcome{ErrorCode: "CHAPTER_SOURCE_UNAVAILABLE"}
	}
	path := file.Name()
	if err := file.Close(); err != nil {
		return Outcome{ErrorCode: "CHAPTER_SOURCE_UNAVAILABLE"}
	}

	windows := make([]frames.ChapterWindow, len(outline))
	for i, chapter := range outline {
		windows[i] = frames.ChapterWindow{ID: chapter.ID, StartMS: chapter.StartMS, EndMS: chapter.EndMS}
	}
	selection, err := frames.SelectChapterFrames(ctx, w.frameExtractor.Capture, path, windows, *attempt.DurationMS)
	if err != nil {
		return Outcome{ErrorCode: "CHAPTER_FRAME_EXTRACTION_FAILED", Retryable: errors.Is(err, context.DeadlineExceeded)}
	}
	draft := make([]chapterFrameDraft, 0, len(selection))
	for _, item := range selection {
		entry := chapterFrameDraft{chapterID: item.ChapterID, reason: item.Reason}
		if item.Sample != nil {
			prepared := frames.Prepare(*item.Sample)
			entry.image = &prepared
		}
		draft = append(draft, entry)
	}
	return Outcome{ChapterFrames: draft, frameStore: w.files}
}

func finishVisualEvidence(ctx context.Context, tx *gorm.DB, task taskRow, now time.Time, source sourceRow, outcome Outcome) error {
	if outcome.ErrorCode != "" {
		return finishFailed(tx, task, now, outcome)
	}
	outline, err := readChapterItems(tx, task.VersionID)
	if errors.Is(err, sql.ErrNoRows) {
		return finishFailed(tx, task, now, Outcome{ErrorCode: "CHAPTER_OUTLINE_UNAVAILABLE"})
	}
	if err != nil {
		return err
	}
	if source.DurationMS == nil || len(outcome.ChapterFrames) == 0 || len(outcome.ChapterFrames) != len(outline) {
		return finishFailed(tx, task, now, Outcome{ErrorCode: "CHAPTER_FRAME_INPUT_CHANGED"})
	}
	for i, pick := range outcome.ChapterFrames {
		chapter := outline[i]
		if pick.chapterID != chapter.ID || (pick.image != nil &&
			(pick.image.TimestampUS < chapter.StartMS*1000 || pick.image.TimestampUS >= min(chapter.EndMS, *source.DurationMS)*1000)) {
			return finishFailed(tx, task, now, Outcome{ErrorCode: "CHAPTER_FRAME_INPUT_CHANGED"})
		}
	}
	items := make([]frames.ChapterSelection, len(outline))
	var digests []string
	for _, pick := range outcome.ChapterFrames {
		if pick.image != nil {
			digests = append(digests, pick.image.SHA256)
		}
	}
	if err := frames.LockObjects(ctx, tx.Statement.ConnPool, digests...); err != nil {
		return err
	}
	selected := 0
	for i, pick := range outcome.ChapterFrames {
		items[i] = frames.ChapterSelection{ChapterID: pick.chapterID, Reason: pick.reason}
		if pick.image != nil {
			frame, err := frames.Publish(ctx, tx.Statement.ConnPool, outcome.frameStore, task.VersionID, *pick.image)
			if err != nil {
				return err
			}
			items[i].Frame = &frame
			selected++
		}
	}
	if selected == 0 {
		return finishFailed(tx, task, now, Outcome{ErrorCode: "CHAPTER_FRAMES_UNAVAILABLE"})
	}
	if err := tx.Exec(`INSERT INTO video_chapter_selections (version_id, generator, items) VALUES (?, ?, ?)`,
		task.VersionID, frames.SelectionGenerator, string(marshalJSON(items))).Error; err != nil {
		return err
	}
	if err := finishSucceeded(tx, task, now); err != nil {
		return err
	}
	return scheduleNote(tx, task.OwnerID, task.VersionID, NoteGenerator)
}

func readChapterItems(db *gorm.DB, version string) ([]Chapter, error) {
	var data []byte
	if err := db.Raw("SELECT items FROM video_chapter_outlines WHERE version_id = ?", version).Row().Scan(&data); err != nil {
		return nil, err
	}
	var items []Chapter
	err := json.Unmarshal(data, &items)
	return items, err
}
