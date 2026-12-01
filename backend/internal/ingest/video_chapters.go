package ingest

import (
	"context"
	"encoding/json"

	"videoassistant/backend/internal/tasks"
)

func (s *Service) GetVideoChapters(ctx context.Context, owner, video string) (tasks.ChapterOutline, error) {
	var row struct {
		VersionID, Generator string
		Items                []byte
	}
	err := s.repo.db.WithContext(ctx).Table("videos AS v").Select("vv.id AS version_id, c.generator, c.items").
		Joins("JOIN "+visibleVersionJoin).
		Joins("JOIN users AS u ON u.id = v.owner_id AND u.status = 'active'").
		Joins("JOIN video_chapter_outlines AS c ON c.version_id = vv.id").
		Where("v.id = ? AND v.owner_id = ? AND v.deleted_at IS NULL", video, owner).Take(&row).Error
	if err != nil {
		return tasks.ChapterOutline{}, found(err)
	}
	outline := tasks.ChapterOutline{VersionID: row.VersionID, Generator: row.Generator}
	err = json.Unmarshal(row.Items, &outline.Items)
	return outline, err
}
