package notes

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"videoassistant/backend/internal/agentservice"
	"videoassistant/backend/internal/idempotency"
	"videoassistant/backend/internal/modelquota"
	"videoassistant/backend/internal/summary"
	"videoassistant/backend/internal/tasks"
)

var (
	ErrNotFound         = errors.New("note or proposal is not accessible")
	ErrInvalidInput     = errors.New("invalid note content, revision or proposal input")
	ErrInvalidChapters  = errors.New("chapter markers must keep their original identities and order")
	ErrProposalNotReady = errors.New("proposal is not ready to apply")
	ErrModelUnavailable = errors.New("a text model is required for this proposal")
)

type RevisionConflict struct{ Current uint64 }

func (RevisionConflict) Error() string { return "the note revision has changed" }

type Repository struct {
	db    *gorm.DB
	model *summary.Client
	quota *modelquota.Ledger
}

func New(db *gorm.DB, model *summary.Client, quota *modelquota.Ledger) *Repository {
	return &Repository{db: db, model: model, quota: quota}
}

type Note struct {
	ID           string               `json:"id"`
	VideoID      string               `json:"video_id"`
	VersionID    string               `json:"version_id"`
	Title        string               `json:"title"`
	BodyMarkdown string               `json:"body_markdown"`
	Revision     uint64               `json:"revision"`
	Evidence     []tasks.NoteEvidence `json:"evidence"`
	Chapters     []Chapter            `json:"chapters"`
	Answers      []AnswerAttachment   `json:"answers"`
}

type Chapter struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	BodyMarkdown string `json:"body_markdown"`
}

type AnswerAttachment struct {
	RunID         string `json:"run_id"`
	AddedRevision uint64 `json:"added_revision"`
	AnswerSnapshot
}

type AnswerSnapshot struct {
	Question string                      `json:"question"`
	Answer   agentservice.TextFactResult `json:"answer"`
}

type Update struct {
	Title        string `json:"title"`
	BodyMarkdown string `json:"body_markdown"`
	Revision     uint64 `json:"revision"`
}

type draft struct {
	Note
	baseline tasks.NoteDocument
}

func (r *Repository) Get(ctx context.Context, owner, id string) (Note, error) {
	return r.transaction(ctx, true, func(tx *gorm.DB) (Note, error) {
		current, err := readDraft(tx, owner, id, false)
		if err != nil {
			return Note{}, err
		}
		return renderDraft(ctx, tx, owner, current)
	})
}

func (r *Repository) Save(ctx context.Context, owner, id string, input Update) (Note, error) {
	input.Title = strings.TrimSpace(input.Title)
	input.BodyMarkdown = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(input.BodyMarkdown)
	if input.Revision == 0 || input.Title == "" || !utf8.ValidString(input.Title) || utf8.RuneCountInString(input.Title) > 255 {
		return Note{}, ErrInvalidInput
	}
	return r.transaction(ctx, false, func(tx *gorm.DB) (Note, error) {
		current, err := readDraft(tx, owner, id, true)
		if err != nil {
			return Note{}, err
		}
		if current.Revision != input.Revision {
			return Note{}, RevisionConflict{current.Revision}
		}
		if _, err := chapterRanges(input.BodyMarkdown, current.baseline); err != nil {
			return Note{}, err
		}
		if current.Title != input.Title || current.BodyMarkdown != input.BodyMarkdown {
			current.Title, current.BodyMarkdown = input.Title, input.BodyMarkdown
			if err := publishDraft(tx, &current); err != nil {
				return Note{}, err
			}
		}
		return renderDraft(ctx, tx, owner, current)
	})
}

func (r *Repository) transaction(ctx context.Context, readOnly bool, action func(*gorm.DB) (Note, error)) (Note, error) {
	var note Note
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		note, err = action(tx)
		return err
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: readOnly})
	return note, err
}

func readDraft(tx *gorm.DB, owner, id string, lock bool) (draft, error) {
	if lock {
		if err := idempotency.LockOwner(tx, owner); err != nil {
			return draft{}, notFound(err)
		}
	}
	var data struct {
		Document           []byte
		VideoID, VersionID string
	}
	baseline := tx.Table("video_illustrated_notes AS source").Select("source.document, vv.id AS version_id, v.id AS video_id").
		Joins("JOIN video_versions vv ON vv.id = source.version_id").
		Joins("JOIN videos v ON v.id = vv.video_id AND v.owner_id = ? AND v.deleted_at IS NULL", owner).
		Joins("JOIN users u ON u.id = v.owner_id AND u.status = 'active'").Where("source.id = ?", id)
	if lock {
		baseline = baseline.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	if err := baseline.Take(&data).Error; err != nil {
		return draft{}, notFound(err)
	}
	var doc tasks.NoteDocument
	if err := json.Unmarshal(data.Document, &doc); err != nil {
		return draft{}, err
	}
	if doc.ID != id || doc.VersionID != data.VersionID || len(doc.Chapters) == 0 {
		return draft{}, ErrNotFound
	}
	note := Note{ID: id, VideoID: data.VideoID, VersionID: data.VersionID, Title: doc.Title, Revision: 1}
	saved := tx.Table("notes").Select("title, body_markdown, revision").Where("illustrated_note_id = ? AND owner_id = ?", id, owner)
	if lock {
		saved = saved.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	var stored struct {
		Title, BodyMarkdown string
		Revision            uint64
	}
	err := saved.Take(&stored).Error
	switch {
	case err == nil:
		note.Title, note.BodyMarkdown, note.Revision = stored.Title, stored.BodyMarkdown, stored.Revision
	case errors.Is(err, gorm.ErrRecordNotFound):
		note.BodyMarkdown = baselineMarkdown(doc)
		if lock {
			err = tx.Table("notes").Create(map[string]any{"id": id, "illustrated_note_id": id, "owner_id": owner,
				"title": note.Title, "body_markdown": note.BodyMarkdown, "revision": note.Revision, "evidence_refs": "[]"}).Error
		} else {
			err = nil
		}
	}
	return draft{Note: note, baseline: doc}, err
}

func publishDraft(tx *gorm.DB, note *draft) error {
	save := tx.Table("notes").Where("id = ? AND revision = ?", note.ID, note.Revision).
		UpdateColumns(map[string]any{"title": note.Title, "body_markdown": note.BodyMarkdown, "revision": note.Revision + 1})
	if save.Error != nil {
		return save.Error
	}
	if save.RowsAffected != 1 {
		return RevisionConflict{note.Revision}
	}
	note.Revision++
	return nil
}

func renderDraft(ctx context.Context, tx *gorm.DB, owner string, current draft) (Note, error) {
	ranges, err := chapterRanges(current.BodyMarkdown, current.baseline)
	if err != nil {
		return Note{}, err
	}
	note := current.Note
	note.Evidence = make([]tasks.NoteEvidence, 0)
	note.Chapters = make([]Chapter, 0, len(ranges))
	for i, region := range ranges {
		chapter := current.baseline.Chapters[i]
		note.Chapters = append(note.Chapters, Chapter{ID: chapter.ID, Title: chapter.Title,
			BodyMarkdown: note.BodyMarkdown[region.start:region.end]})
		for _, block := range chapter.Blocks {
			note.Evidence = append(note.Evidence, block.Evidence)
		}
	}
	note.Answers, err = readAttachments(ctx, tx, owner, note)
	return note, err
}

func notFound(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound
	}
	return err
}
