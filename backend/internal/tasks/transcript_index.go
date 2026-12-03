package tasks

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"gorm.io/gorm"

	"videoassistant/backend/internal/embedding"
	"videoassistant/backend/internal/indexing"
	"videoassistant/backend/internal/modelquota"
)

const (
	StageIndexBuild   = "build_transcript_index"
	StageIndexPublish = "publish_transcript_index"
)

func isIndexStage(stage string) bool {
	return stage == StageIndexBuild || stage == StageIndexPublish
}

func scheduleIndexBuild(tx *gorm.DB, owner, version, key string, plan *ProcessingPlan) error {
	if key == "" || !hasStage(plan, StageIndexBuild) {
		return nil
	}
	var needed bool
	err := tx.Raw(`SELECT EXISTS(
		SELECT 1 FROM segments WHERE version_id = ? AND modality = 'transcript'
	) AND NOT EXISTS (
		SELECT 1 FROM index_publications WHERE version_id = ? AND modality = 'transcript'
	) AND NOT EXISTS (
		SELECT 1 FROM processing_tasks WHERE owner_id = ? AND version_id = ? AND stage = ? AND config_sha256 = ?
	)`, version, version, owner, version, StageIndexBuild, key).Row().Scan(&needed)
	if err != nil || !needed {
		return err
	}
	return enqueueStage(tx, owner, version, StageIndexBuild, key)
}

func (w *Worker) processIndexStage(ctx context.Context, attempt Attempt) Outcome {
	indexer := w.repo.indexer
	if indexer.Key() == "" || indexer.Key() != attempt.InputKey {
		return Outcome{ErrorCode: "INDEX_CONFIGURATION_CHANGED"}
	}
	db, err := w.repo.db.DB()
	if err != nil {
		return Outcome{ErrorCode: "INDEX_STORAGE_UNAVAILABLE", Retryable: true}
	}
	if attempt.Stage == StageIndexPublish {
		if attempt.IndexBuildID == nil {
			return Outcome{ErrorCode: "INDEX_BUILD_MISSING"}
		}
		draft, err := indexer.PreparePublication(ctx, db, attempt.OwnerID, attempt.VersionID, *attempt.IndexBuildID)
		if err != nil {
			return indexFailure(err, "INDEX_VERIFICATION_FAILED")
		}
		return Outcome{indexPublication: draft}
	}
	build, err := indexer.Build(ctx, db, attempt.OwnerID, attempt.VersionID,
		func(ctx context.Context, client *embedding.Client, text string) (embedding.Result, error) {
			return w.embedIndexText(ctx, attempt, client, text)
		})
	if err != nil {
		return indexFailure(err, "INDEX_BUILD_FAILED")
	}
	return Outcome{indexBuildID: build}
}

func indexFailure(err error, code string) Outcome {
	switch {
	case errors.Is(err, indexing.ErrNoTranscript):
		return Outcome{ErrorCode: "INDEX_TRANSCRIPT_UNAVAILABLE"}
	case errors.Is(err, modelquota.ErrQuotaExceeded):
		return Outcome{ErrorCode: "MODEL_QUOTA_EXCEEDED", Retryable: true}
	case errors.Is(err, modelquota.ErrPendingUsage), errors.Is(err, embedding.ErrResponseUnknown):
		return Outcome{ErrorCode: "INDEX_MODEL_RESPONSE_UNKNOWN"}
	case errors.Is(err, modelquota.ErrAttemptLost):
		return Outcome{ErrorCode: "INDEX_ATTEMPT_EXPIRED"}
	default:
		return Outcome{ErrorCode: code, Retryable: true}
	}
}

func (w *Worker) embedIndexText(ctx context.Context, attempt Attempt, client *embedding.Client, text string) (embedding.Result, error) {
	if w.repo.modelLedger == nil {
		return embedding.Result{}, modelquota.ErrQuotaExceeded
	}
	meter := w.repo.modelLedger.ForTaskCall(attempt.OwnerID, attempt.TaskID, attempt.ID, attempt.Epoch)
	id, err := meter.Reserve(ctx, client.Model(), int64(len(text))+16)
	if err != nil {
		return embedding.Result{}, err
	}
	call, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	result, err := client.EmbedWithRequestID(call, text, id)
	account, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	if reportErr := meter.Report(account, result.Usage, errors.Is(err, embedding.ErrResponseUnknown)); reportErr != nil {
		return embedding.Result{}, errors.Join(modelquota.ErrPendingUsage, reportErr)
	}
	return result, err
}

func finishIndexStage(ctx context.Context, tx *gorm.DB, task taskRow, now time.Time, outcome Outcome) error {
	if outcome.ErrorCode != "" {
		return finishFailed(tx, task, now, outcome)
	}
	if task.Stage == StageIndexBuild {
		if outcome.indexBuildID == "" {
			return finishFailed(tx, task, now, Outcome{ErrorCode: "INDEX_BUILD_MISSING"})
		}
		if err := tx.Table("processing_tasks").Where("id = ?", task.ID).UpdateColumn("index_build_id", outcome.indexBuildID).Error; err != nil {
			return err
		}
		id, err := createStage(tx, task.OwnerID, task.VersionID, StageIndexPublish, task.ConfigSHA256)
		if err != nil {
			return err
		}
		if err := tx.Table("processing_tasks").Where("id = ?", id).UpdateColumn("index_build_id", outcome.indexBuildID).Error; err != nil {
			return err
		}
	} else {
		if task.IndexBuildID == nil || outcome.indexPublication == nil {
			return finishFailed(tx, task, now, Outcome{ErrorCode: "INDEX_BUILD_MISSING"})
		}
		sqlTx, ok := tx.Statement.ConnPool.(*sql.Tx)
		if !ok {
			return errors.New("index publication requires an active SQL transaction")
		}
		if err := outcome.indexPublication.StoreFirst(ctx, sqlTx, task.OwnerID, task.VersionID, *task.IndexBuildID); err != nil {
			if errors.Is(err, indexing.ErrVerifiedBuildRequired) || errors.Is(err, indexing.ErrNoTranscript) {
				return finishFailed(tx, task, now, Outcome{ErrorCode: "INDEX_INPUT_CHANGED"})
			}
			return err
		}
	}
	return finishSucceeded(tx, task, now)
}
