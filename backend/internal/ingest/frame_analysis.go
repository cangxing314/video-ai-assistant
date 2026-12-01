package ingest

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"videoassistant/backend/internal/idempotency"
	"videoassistant/backend/internal/tasks"
	"videoassistant/backend/internal/vision"
)

var ErrVisionNotConfigured = errors.New("vision model is not configured")

type FrameAnalysisPage struct {
	FrameID     string                `json:"frame_id"`
	VersionID   string                `json:"version_id"`
	TimestampUS int64                 `json:"timestamp_us"`
	Items       []tasks.FrameAnalysis `json:"items"`
}

func (s *Service) StartFrameAnalysis(ctx context.Context, owner, video, version, frameID string, kind vision.Kind) (tasks.FrameAnalysis, error) {
	if !kind.Valid() {
		return tasks.FrameAnalysis{}, InvalidInput("kind must be ocr or describe")
	}
	var analysis tasks.FrameAnalysis
	err := s.repo.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := idempotency.LockOwner(tx, owner); err != nil {
			return found(err)
		}
		frame, err := readAuthorizedFrame(tx.Clauses(clause.Locking{Strength: "UPDATE"}), owner, video, frameID)
		if err != nil {
			return err
		}
		if frame.VersionID != version {
			return ErrVersionChanged
		}
		if s.visionClient == nil {
			return ErrVisionNotConfigured
		}
		analysis, err = tasks.ScheduleFrameAnalysis(tx, owner, frame, kind, s.visionClient.InputKey(frame, kind))
		return err
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	return analysis, err
}

func (s *Service) ListFrameAnalyses(ctx context.Context, owner, video, frameID string) (FrameAnalysisPage, error) {
	var page FrameAnalysisPage
	err := s.repo.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		frame, err := readAuthorizedFrame(tx, owner, video, frameID)
		if err != nil {
			return err
		}
		page = FrameAnalysisPage{FrameID: frame.ID, VersionID: frame.VersionID, TimestampUS: frame.TimestampUS, Items: []tasks.FrameAnalysis{}}
		var rows []struct {
			TaskID, Status string
			ErrorCode      *string
			Kind           vision.Kind
			Result         []byte
		}
		err = tx.Raw(`SELECT task_id, status, error_code, kind, result FROM (
			SELECT a.task_id, t.status, t.error_code, a.kind, a.result,
				ROW_NUMBER() OVER (PARTITION BY a.kind ORDER BY a.created_at DESC, a.task_id DESC) AS latest
			FROM video_frame_analyses a JOIN processing_tasks t ON t.id = a.task_id
			WHERE a.frame_id = ? AND t.owner_id = ? AND t.version_id = ?
		) AS ranked WHERE latest = 1 ORDER BY kind`, frame.ID, owner, frame.VersionID).Scan(&rows).Error
		if err != nil {
			return err
		}
		for _, row := range rows {
			item := tasks.FrameAnalysis{TaskID: row.TaskID, Kind: row.Kind, Status: row.Status, ErrorCode: row.ErrorCode}
			if len(row.Result) != 0 && row.Status == "succeeded" {
				var result vision.Result
				if err := json.Unmarshal(row.Result, &result); err != nil {
					return err
				}
				item.Result = &result
			}
			page.Items = append(page.Items, item)
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	return page, err
}
