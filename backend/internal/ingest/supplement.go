package ingest

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"videoassistant/backend/internal/idempotency"
	"videoassistant/backend/internal/summary"
	"videoassistant/backend/internal/tasks"
	"videoassistant/backend/internal/transcript"
)

var ErrVersionChanged = errors.New("the video version has changed")

func (r *Repository) WithSummaryPlanner(client *summary.Client) *Repository {
	configured := *r
	configured.summaryPlanner = client
	return &configured
}

func (r *Repository) WithAutomaticIndex(key string) *Repository {
	configured := *r
	configured.indexKey = key
	return &configured
}

func (s *Service) AddProcessingOptions(ctx context.Context, owner, video, version string, options []string) (Video, error) {
	options, err := normalizeOptions(options)
	if err != nil {
		return Video{}, err
	}
	err = s.repo.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := idempotency.LockOwner(tx, owner); err != nil {
			return found(err)
		}
		var current struct{ VersionID *string }
		err := tx.Table("videos AS v").Select("vv.id AS version_id").Joins("LEFT JOIN "+visibleVersionJoin).
			Where("v.id = ? AND v.owner_id = ? AND v.deleted_at IS NULL", video, owner).
			Clauses(clause.Locking{Strength: "UPDATE"}).Take(&current).Error
		if err != nil {
			return found(err)
		}
		if current.VersionID == nil || *current.VersionID != version {
			return ErrVersionChanged
		}
		if s.repo.summaryPlanner != nil && slices.Contains(options, "summary") {
			_, err := s.repo.summaryPlanner.DescribeInput(ctx, tx.Statement.ConnPool, owner, version)
			if errors.Is(err, summary.ErrTranscriptTooLarge) {
				return InvalidInput("文字稿超过单次摘要的大小上限，请缩短素材后重试。")
			}
			if err != nil && !errors.Is(err, transcript.ErrNoTranscript) {
				return err
			}
		}
		var existing int64
		if err := tx.Table("version_processing_options").Where("version_id = ? AND option_name IN ?", version, options).
			Count(&existing).Error; err != nil {
			return err
		}
		additions := make([]map[string]any, 0, len(options))
		for _, option := range options {
			additions = append(additions, map[string]any{"version_id": version, "option_name": option})
		}
		if err := tx.Table("version_processing_options").Clauses(clause.OnConflict{DoUpdates: []clause.Assignment{
			{Column: clause.Column{Name: "option_name"}, Value: clause.Column{Name: "option_name"}},
		}}).Create(additions).Error; err != nil {
			return err
		}
		if err := tasks.ScheduleSelectedOutputs(ctx, tx, s.repo.summaryPlanner, s.repo.indexKey, owner, version); err != nil {
			return err
		}
		if existing != int64(len(options)) {
			return tasks.RecordOptionsChanged(tx, version)
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return Video{}, err
	}
	return s.repo.video(ctx, owner, video)
}
