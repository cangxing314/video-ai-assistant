package tasks

import (
	"context"
	"database/sql"
	"time"

	"gorm.io/gorm"
	"videoassistant/backend/internal/paging"
)

type HistoryTask struct {
	Task
	VideoID    string    `json:"video_id"`
	VideoTitle string    `json:"video_title"`
	VersionID  string    `json:"version_id"`
	CreatedAt  time.Time `json:"created_at"`
}

type AttemptInfo struct {
	AttemptNo  uint64     `json:"attempt_no"`
	Status     string     `json:"status"`
	ErrorCode  *string    `json:"error_code"`
	StartedAt  time.Time  `json:"started_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

func visibleTasks(db *gorm.DB, owner string) *gorm.DB {
	return db.Table("processing_tasks AS t").
		Joins("JOIN video_versions AS vv ON vv.id = t.version_id").
		Joins("JOIN videos AS v ON v.id = vv.video_id AND v.owner_id = t.owner_id AND v.deleted_at IS NULL").
		Joins("JOIN users AS u ON u.id = t.owner_id AND u.status = 'active'").
		Where("t.owner_id = ?", owner)
}

type HistoryFilter struct {
	Version, Batch, Status, Before string
	Limit                          int
}

func (r *Repository) List(ctx context.Context, owner string, filter HistoryFilter) (paging.Page[HistoryTask], error) {
	query := visibleTasks(r.db.WithContext(ctx), owner).
		Select("t.*, v.id AS video_id, v.title AS video_title")
	if filter.Version != "" {
		query = query.Where("t.version_id = ?", filter.Version)
	}
	if filter.Batch != "" {
		query = query.Where("EXISTS (SELECT 1 FROM import_items i WHERE i.owner_id = t.owner_id AND i.batch_id = ? AND i.version_id = t.version_id)", filter.Batch)
	}
	if filter.Status != "" {
		query = query.Where("t.status = ?", filter.Status)
	}
	return paging.Recent(query, "processing_tasks", "t", owner, filter.Before, filter.Limit, func(task HistoryTask) string { return task.ID })
}

func (r *Repository) Attempts(ctx context.Context, owner, task string) ([]AttemptInfo, error) {
	result := make([]AttemptInfo, 0)
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var owned Task
		if err := visibleTasks(tx, owner).Select("t.id").Where("t.id = ?", task).Take(&owned).Error; err != nil {
			return notFound(err)
		}
		return tx.Table("task_attempts").Select("attempt_no, status, started_at, finished_at, error_detail->>'$.code' AS error_code").
			Where("task_id = ?", task).Order("attempt_no DESC").Find(&result).Error
	}, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	return result, err
}
