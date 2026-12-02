package cleanup

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"videoassistant/backend/internal/frames"
	"videoassistant/backend/internal/indexing"
	"videoassistant/backend/internal/storage"
)

type VideoWorker struct {
	db     *gorm.DB
	files  *storage.Local
	milvus string
	logger *slog.Logger
}

func NewVideoWorker(db *gorm.DB, files *storage.Local, milvus string, logger *slog.Logger) *VideoWorker {
	return &VideoWorker{db: db, files: files, milvus: milvus, logger: logger}
}

type videoJob struct {
	VideoID, OwnerID, FrameAfter, BuildAfter string
	RequestID                                *string
	AttemptCount                             uint64
	SourcesDone                              bool
}

var errIndexWritePending = errors.New("vector write lease is still active")

func (w *VideoWorker) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if _, err := w.RunNext(ctx); err != nil && ctx.Err() == nil {
			w.logger.Error("video cleanup transaction failed")
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}

func (w *VideoWorker) RunNext(ctx context.Context) (bool, error) {
	var job videoJob
	err := w.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		err := tx.Table("video_cleanup_jobs AS j").
			Select("j.*, (SELECT owner_id FROM videos WHERE id = j.video_id) AS owner_id").
			Where(`j.status IN ('pending','running') AND j.next_run_at <= UTC_TIMESTAMP(6)
				AND EXISTS (SELECT 1 FROM videos v WHERE v.id = j.video_id AND v.deleted_at IS NOT NULL)`).
			Order("j.next_run_at, j.video_id").Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).Take(&job).Error
		if err != nil {
			return err
		}
		job.AttemptCount++
		return tx.Table("video_cleanup_jobs").Where("video_id = ?", job.VideoID).Updates(map[string]any{
			"status": "running", "attempt_count": job.AttemptCount,
			"next_run_at": gorm.Expr("TIMESTAMPADD(SECOND, 60, UTC_TIMESTAMP(6))"),
		}).Error
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	work, cancel := context.WithTimeout(ctx, 40*time.Second)
	done, code := w.cleanPage(work, &job)
	cancel()
	status, delay := "pending", 0
	if code != "" {
		delay = min(5*(1<<min(job.AttemptCount-1, 5)), 120)
	} else if done {
		status = "succeeded"
	}
	store, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	var errorCode any
	if code != "" {
		errorCode = code
	}
	saved := w.db.WithContext(store).Exec(`UPDATE video_cleanup_jobs SET status = ?, last_error_code = ?,
		next_run_at = TIMESTAMPADD(SECOND, ?, UTC_TIMESTAMP(6)), finished_at = IF(? = 'succeeded', UTC_TIMESTAMP(6), NULL),
		sources_done = ?, frame_after = ?, build_after = ?
		WHERE video_id = ? AND attempt_count = ? AND status = 'running'`,
		status, errorCode, delay, status, job.SourcesDone, job.FrameAfter, job.BuildAfter, job.VideoID, job.AttemptCount)
	if saved.Error == nil && saved.RowsAffected == 1 {
		w.logger.Info("video cleanup attempt recorded", "request_id", job.RequestID, "video_id", job.VideoID,
			"attempt", job.AttemptCount, "status", status, "error_code", code)
	}
	return true, saved.Error
}

func (w *VideoWorker) cleanPage(ctx context.Context, job *videoJob) (bool, string) {
	if !job.SourcesDone {
		if err := w.removeSources(ctx, job.OwnerID, job.VideoID); err != nil {
			return false, "SOURCE_CLEANUP_FAILED"
		}
		job.SourcesDone = true
	}
	const framePage = 32
	var digests []string
	err := w.db.WithContext(ctx).Raw(`SELECT DISTINCT f.sha256 FROM video_frames f
		JOIN video_versions vv ON vv.id = f.version_id WHERE vv.video_id = ? AND f.sha256 > ?
		ORDER BY f.sha256 LIMIT ?`, job.VideoID, job.FrameAfter, framePage).Scan(&digests).Error
	if err != nil {
		return false, "FRAME_CLEANUP_FAILED"
	}
	for _, digest := range digests {
		if err := w.removeFrame(ctx, digest); err != nil {
			return false, "FRAME_CLEANUP_FAILED"
		}
		job.FrameAfter = digest
	}
	if len(digests) == framePage {
		return false, ""
	}
	more, err := w.removeVectorPage(ctx, job)
	switch {
	case errors.Is(err, errIndexWritePending):
		return false, "INDEX_WRITE_PENDING"
	case err != nil:
		return false, "VECTOR_CLEANUP_FAILED"
	default:
		return !more, ""
	}
}

func (w *VideoWorker) removeSources(ctx context.Context, owner, video string) error {
	return w.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var uploads []struct {
			StagingObjectKey string
			SourceObjectKey  *string
		}
		if err := tx.Raw(`SELECT staging_object_key, source_object_key FROM upload_intents
			WHERE owner_id = ? AND confirmed_video_id = ? FOR UPDATE`, owner, video).Scan(&uploads).Error; err != nil {
			return err
		}
		var sourceKeys []string
		if err := tx.Raw(`SELECT original_object_key FROM videos WHERE id = ?
			UNION SELECT a.object_key FROM artifacts a JOIN video_versions vv ON vv.id = a.version_id
			WHERE vv.video_id = ? AND a.kind IN ('source_media','source_verified')`, video, video).Scan(&sourceKeys).Error; err != nil {
			return err
		}
		for _, upload := range uploads {
			if err := w.files.RemoveObject(upload.StagingObjectKey); err != nil {
				return err
			}
			if upload.SourceObjectKey != nil {
				sourceKeys = append(sourceKeys, *upload.SourceObjectKey)
			}
		}
		for _, key := range sourceKeys {
			if strings.HasPrefix(key, "sources/") {
				if err := w.files.RemoveObject(key); err != nil {
					return err
				}
			}
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
}

func (w *VideoWorker) removeFrame(ctx context.Context, digest string) error {
	return w.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := frames.LockObjects(ctx, tx.Statement.ConnPool, digest); err != nil {
			return err
		}
		var referenced bool
		err := tx.Raw(`SELECT EXISTS(SELECT 1 FROM video_frames f JOIN video_versions vv ON vv.id = f.version_id
			JOIN videos v ON v.id = vv.video_id WHERE f.sha256 = ? AND v.deleted_at IS NULL)`, digest).Row().Scan(&referenced)
		if err != nil || referenced {
			return err
		}
		return w.files.RemoveFrame(digest)
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
}

func (w *VideoWorker) removeVectorPage(ctx context.Context, job *videoJob) (bool, error) {
	const buildPage = 8
	var targets []struct {
		BuildID, VersionID, CollectionName, MilvusEndpoint string
		Writing                                            bool
	}
	err := w.db.WithContext(ctx).Raw(`SELECT w.build_id, w.version_id, w.collection_name, w.milvus_endpoint,
		COALESCE(w.write_until > UTC_TIMESTAMP(6), FALSE) AS writing
		FROM index_vector_writes w JOIN video_versions vv ON vv.id = w.version_id
		WHERE vv.video_id = ? AND w.build_id > ?
		UNION ALL
		SELECT b.id, b.version_id, b.collection_name, '', FALSE FROM index_builds b
		JOIN video_versions vv ON vv.id = b.version_id
		WHERE vv.video_id = ? AND b.id > ? AND NOT EXISTS (SELECT 1 FROM index_vector_writes w WHERE w.build_id = b.id)
		ORDER BY build_id LIMIT ?`, job.VideoID, job.BuildAfter, job.VideoID, job.BuildAfter, buildPage).Scan(&targets).Error
	if err != nil {
		return false, err
	}
	for _, target := range targets {
		if target.Writing {
			return false, errIndexWritePending
		}
		endpoint := target.MilvusEndpoint
		if endpoint == "" {
			endpoint = w.milvus
		}
		call, cancel := context.WithTimeout(ctx, 8*time.Second)
		err := indexing.DeleteBuildVectors(call, endpoint, target.CollectionName, job.OwnerID, target.VersionID, target.BuildID)
		cancel()
		if err != nil {
			return false, err
		}
		job.BuildAfter = target.BuildID
	}
	return len(targets) == buildPage, nil
}
