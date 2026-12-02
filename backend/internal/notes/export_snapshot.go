package notes

import (
	"context"
	"database/sql"

	"gorm.io/gorm"

	"videoassistant/backend/internal/collections"
	"videoassistant/backend/internal/conversations"
)

type ExportSnapshot struct {
	Collection *collections.Overview
	Notes      []Note
}

func (r *Repository) SnapshotExport(ctx context.Context, owner, collectionID, noteID string, revision uint64) (ExportSnapshot, error) {
	var snapshot ExportSnapshot
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if noteID != "" {
			note, err := readExportNote(ctx, tx, owner, noteID, revision)
			snapshot.Notes = []Note{note}
			return err
		}
		overview, err := collections.ReadOverview(tx, owner, collectionID, revision)
		if err != nil {
			return err
		}
		snapshot.Collection = &overview
		for _, item := range overview.Items {
			if item.NoteID == nil {
				continue
			}
			note, err := readExportNote(ctx, tx, owner, *item.NoteID, *item.NoteRevision)
			if err != nil {
				return err
			}
			snapshot.Notes = append(snapshot.Notes, note)
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	return snapshot, err
}

func readExportNote(ctx context.Context, tx *gorm.DB, owner, id string, revision uint64) (Note, error) {
	current, err := readDraft(tx, owner, id, false)
	if err != nil {
		return Note{}, err
	}
	if revision != 0 && current.Revision != revision {
		return Note{}, RevisionConflict{current.Revision}
	}
	return renderDraft(ctx, tx, owner, current)
}

// CheckExportAccess rechecks the frozen scope in a fresh snapshot before any archive bytes are delivered.
func (r *Repository) CheckExportAccess(ctx context.Context, owner string, snapshot ExportSnapshot) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if snapshot.Collection != nil {
			if err := collections.CheckOverviewMembers(tx, owner, *snapshot.Collection); err != nil {
				return err
			}
		}
		for _, note := range snapshot.Notes {
			current, err := readDraft(tx, owner, note.ID, false)
			if err != nil {
				return err
			}
			if current.VideoID != note.VideoID || current.VersionID != note.VersionID {
				return ErrNotFound
			}
			for _, item := range note.Answers {
				if _, _, err := conversations.ReadAnswerForNote(ctx, tx, owner, item.RunID, note.VideoID, note.VersionID); err != nil {
					return err
				}
			}
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
}
