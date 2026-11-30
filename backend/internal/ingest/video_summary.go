package ingest

import (
	"context"
	"database/sql"
	"errors"

	"videoassistant/backend/internal/summary"
	"videoassistant/backend/internal/transcript"
)

func (s *Service) GetVideoSummary(ctx context.Context, owner, id string) (summary.Result, error) {
	return s.repo.videoSummary(ctx, owner, id)
}

func (r *Repository) videoSummary(ctx context.Context, owner, id string) (summary.Result, error) {
	db, err := r.db.DB()
	if err != nil {
		return summary.Result{}, err
	}
	// 版本、文字稿和摘要用同一个读快照，避免拼到版本切换前后的数据。
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return summary.Result{}, err
	}
	defer tx.Rollback()

	var versionID string
	err = tx.QueryRowContext(ctx, `SELECT vv.id FROM videos AS v JOIN `+visibleVersionJoin+`
		WHERE v.id = ? AND v.owner_id = ? AND v.deleted_at IS NULL
		AND EXISTS (SELECT 1 FROM transcript_summaries WHERE version_id = vv.id)`, id, owner).
		Scan(&versionID)
	var result summary.Result
	if err == nil {
		result, err = summary.ReadLatestForVersion(ctx, tx, owner, versionID)
	}
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, transcript.ErrNoTranscript) {
		return summary.Result{}, ErrNotFound
	}
	return result, err
}
