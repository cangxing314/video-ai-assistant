package ingest

import (
	"context"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"videoassistant/backend/internal/idempotency"
	"videoassistant/backend/internal/observability"
)

func (s *Service) DeleteVideo(ctx context.Context, owner, video string) error {
	return s.repo.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := idempotency.LockOwner(tx, owner); err != nil {
			return found(err)
		}
		var row struct{ DeletedAt *time.Time }
		if err := tx.Table("videos").Select("deleted_at").Where("id = ? AND owner_id = ?", video, owner).
			Clauses(clause.Locking{Strength: "UPDATE"}).Take(&row).Error; err != nil {
			return found(err)
		}
		if row.DeletedAt == nil {
			if err := tx.Table("videos").Where("id = ?", video).UpdateColumn("deleted_at", gorm.Expr("UTC_TIMESTAMP(6)")).Error; err != nil {
				return err
			}
			if err := tx.Exec(`UPDATE collections c JOIN collection_items i ON i.collection_id = c.id AND i.owner_id = c.owner_id
				SET c.revision = c.revision + 1 WHERE i.owner_id = ? AND i.video_id = ?`, owner, video).Error; err != nil {
				return err
			}
		}
		return tx.Exec(`INSERT INTO video_cleanup_jobs (video_id, request_id) VALUES (?, ?)
			ON DUPLICATE KEY UPDATE video_id = video_cleanup_jobs.video_id`, video, observability.RequestID(ctx)).Error
	})
}
