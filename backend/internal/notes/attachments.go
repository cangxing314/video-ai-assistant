package notes

import (
	"context"
	"encoding/json"
	"errors"

	"gorm.io/gorm"

	"videoassistant/backend/internal/conversations"
)

func (r *Repository) AttachAnswer(ctx context.Context, owner, id, run string, revision uint64) (Note, error) {
	if revision == 0 {
		return Note{}, ErrInvalidInput
	}
	return r.transaction(ctx, false, func(tx *gorm.DB) (Note, error) {
		current, err := readDraft(tx, owner, id, true)
		if err != nil {
			return Note{}, err
		}
		question, answer, err := conversations.ReadAnswerForNote(ctx, tx, owner, run, current.VideoID, current.VersionID)
		if err != nil {
			return Note{}, err
		}
		var attached struct{ AddedRevision uint64 }
		err = tx.Table("note_answer_attachments").Where("note_id = ? AND run_id = ?", id, run).Take(&attached).Error
		if err == nil && (current.Revision == revision || attached.AddedRevision-1 == revision) {
			return renderDraft(ctx, tx, owner, current)
		}
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return Note{}, err
		}
		if current.Revision != revision {
			return Note{}, RevisionConflict{current.Revision}
		}
		snapshot, err := json.Marshal(AnswerSnapshot{Question: question, Answer: *answer})
		if err != nil {
			return Note{}, err
		}
		if err := publishDraft(tx, &current); err != nil {
			return Note{}, err
		}
		if err := tx.Table("note_answer_attachments").Create(map[string]any{
			"note_id": id, "run_id": run, "added_revision": current.Revision, "answer_snapshot": string(snapshot),
		}).Error; err != nil {
			return Note{}, err
		}
		return renderDraft(ctx, tx, owner, current)
	})
}

func readAttachments(ctx context.Context, tx *gorm.DB, owner string, note Note) ([]AnswerAttachment, error) {
	var rows []struct {
		RunID          string
		AddedRevision  uint64
		AnswerSnapshot []byte
	}
	if err := tx.Table("note_answer_attachments").Where("note_id = ?", note.ID).Order("added_revision").Find(&rows).Error; err != nil {
		return nil, err
	}
	answers := make([]AnswerAttachment, 0, len(rows))
	for _, row := range rows {
		if _, _, err := conversations.ReadAnswerForNote(ctx, tx, owner, row.RunID, note.VideoID, note.VersionID); err != nil {
			if errors.Is(err, conversations.ErrNotFound) {
				continue
			}
			return nil, err
		}
		item := AnswerAttachment{RunID: row.RunID, AddedRevision: row.AddedRevision}
		if err := json.Unmarshal(row.AnswerSnapshot, &item.AnswerSnapshot); err != nil {
			return nil, err
		}
		if item.Answer.RunID != row.RunID || item.Answer.Answer == nil {
			return nil, ErrNotFound
		}
		answers = append(answers, item)
	}
	return answers, nil
}
