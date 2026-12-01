package ingest

import (
	"context"
	"encoding/json"

	"videoassistant/backend/internal/tasks"
)

func (s *Service) GetIllustratedNote(ctx context.Context, owner, video string) (tasks.NoteDocument, error) {
	var row struct{ Document []byte }
	err := s.repo.db.WithContext(ctx).Table("videos AS v").Select("n.document").
		Joins("JOIN "+visibleVersionJoin).
		Joins("JOIN users AS u ON u.id = v.owner_id AND u.status = 'active'").
		Joins("JOIN video_illustrated_notes AS n ON n.version_id = vv.id").
		Where("v.id = ? AND v.owner_id = ? AND v.deleted_at IS NULL", video, owner).Take(&row).Error
	if err != nil {
		return tasks.NoteDocument{}, found(err)
	}
	var document tasks.NoteDocument
	err = json.Unmarshal(row.Document, &document)
	return document, err
}
