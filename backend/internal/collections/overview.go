package collections

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"gorm.io/gorm"

	"videoassistant/backend/internal/tasks"
	"videoassistant/backend/internal/videos"
)

type Overview struct {
	Collection
	Items []OverviewItem `json:"items"`
}

type OverviewItem struct {
	Member
	Title        string          `json:"title"`
	VersionID    *string         `json:"version_id"`
	NoteID       *string         `json:"note_id"`
	NoteRevision *uint64         `json:"note_revision"`
	Chapters     []tasks.Chapter `json:"chapters" gorm:"-"`
}

func (s *Service) Overview(ctx context.Context, owner, id string) (Overview, error) {
	var result Overview
	err := s.repo.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		result, err = ReadOverview(tx, owner, id, 0)
		return err
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	return result, err
}

// ReadOverview uses the caller's read snapshot so exports can freeze the directory and drafts together.
func ReadOverview(tx *gorm.DB, owner, id string, revision uint64) (Overview, error) {
	row, err := loadOverviewCollection(tx, owner, id, revision)
	if err != nil {
		return Overview{}, err
	}
	var rows []struct {
		OverviewItem `gorm:"embedded"`
		Outline      []byte
	}
	err = visibleMembers(tx, &row).Select(`m.video_id, m.position, v.title, vv.id AS version_id,
		base.id AS note_id, IF(base.id IS NULL, NULL, COALESCE(n.revision, 1)) AS note_revision, ch.items AS outline`).
		Joins("LEFT JOIN " + videos.CurrentVersionJoin).
		Joins("LEFT JOIN video_chapter_outlines ch ON ch.version_id = vv.id").
		Joins("LEFT JOIN video_illustrated_notes base ON base.version_id = vv.id").
		Joins("LEFT JOIN notes n ON n.illustrated_note_id = base.id AND n.owner_id = m.owner_id").
		Order("m.position").Find(&rows).Error
	if err != nil {
		return Overview{}, err
	}
	result := Overview{Collection: row.Collection, Items: make([]OverviewItem, 0, len(rows))}
	for _, item := range rows {
		item.Chapters = make([]tasks.Chapter, 0)
		if len(item.Outline) > 0 {
			if err := json.Unmarshal(item.Outline, &item.Chapters); err != nil {
				return Overview{}, err
			}
		}
		result.Items = append(result.Items, item.OverviewItem)
	}
	return result, nil
}

func CheckOverviewMembers(tx *gorm.DB, owner string, overview Overview) error {
	row, err := loadOverviewCollection(tx, owner, overview.ID, overview.Revision)
	if err != nil {
		return err
	}
	var current []Member
	if err := visibleMembers(tx, &row).Order("m.position").Find(&current).Error; err != nil {
		return err
	}
	if !slices.EqualFunc(current, overview.Items, func(a Member, b OverviewItem) bool { return a == b.Member }) {
		return ErrNotFound
	}
	return nil
}

func loadOverviewCollection(tx *gorm.DB, owner, id string, revision uint64) (collectionRow, error) {
	var row collectionRow
	err := tx.Table("collections AS c").Select("c.*").
		Joins("JOIN users AS u ON u.id = c.owner_id AND u.status = 'active'").
		Where("c.owner_id = ? AND c.id = ?", owner, id).Take(&row).Error
	if err == nil && revision != 0 && row.Revision != revision {
		return row, RevisionConflict{row.Revision}
	}
	return row, mapNotFound(err)
}
