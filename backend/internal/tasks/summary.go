package tasks

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"videoassistant/backend/internal/modelquota"
	"videoassistant/backend/internal/summary"
	"videoassistant/backend/internal/transcript"
)

func (w *Worker) processSummary(ctx context.Context, attempt Attempt) Outcome {
	if w.summarizer == nil {
		return Outcome{ErrorCode: "SUMMARY_MODEL_NOT_CONFIGURED"}
	}
	if attempt.InputKey == "" {
		return Outcome{ErrorCode: "SUMMARY_INPUT_CHANGED"}
	}
	db, err := w.repo.db.DB()
	if err != nil {
		return Outcome{ErrorCode: "SUMMARY_GENERATION_FAILED"}
	}
	request, cancel := context.WithTimeout(ctx, modelquota.RequestTimeout)
	defer cancel()
	var meter *modelquota.Meter
	if w.repo.modelLedger != nil {
		meter = w.repo.modelLedger.ForAttempt(attempt.OwnerID, attempt.TaskID, attempt.ID, attempt.Epoch)
	}
	draft, err := w.summarizer.PrepareMeasuredDraft(request, db, attempt.OwnerID, attempt.VersionID, attempt.InputKey, meter)
	switch {
	case err == nil:
		return Outcome{Summary: &draft}
	case errors.Is(err, summary.ErrInputChanged):
		return Outcome{ErrorCode: "SUMMARY_INPUT_CHANGED"}
	case errors.Is(err, transcript.ErrNoTranscript):
		return Outcome{ErrorCode: "SUMMARY_TRANSCRIPT_UNAVAILABLE"}
	case errors.Is(err, summary.ErrTranscriptTooLarge):
		return Outcome{ErrorCode: "SUMMARY_INPUT_TOO_LARGE"}
	case errors.Is(err, summary.ErrModelResponseUnknown), errors.Is(err, modelquota.ErrPendingUsage):
		return Outcome{ErrorCode: "SUMMARY_MODEL_RESPONSE_UNKNOWN"}
	case errors.Is(err, modelquota.ErrQuotaExceeded):
		return Outcome{ErrorCode: "MODEL_QUOTA_EXCEEDED"}
	case errors.Is(err, modelquota.ErrAttemptLost):
		return Outcome{ErrorCode: "SUMMARY_ATTEMPT_EXPIRED"}
	default:
		return Outcome{ErrorCode: "SUMMARY_GENERATION_FAILED"}
	}
}

func finishSummary(ctx context.Context, tx *gorm.DB, task taskRow, now time.Time, outcome Outcome) error {
	if outcome.ErrorCode != "" {
		return finishFailed(tx, task, now, outcome)
	}
	if outcome.Summary == nil {
		return finishFailed(tx, task, now, Outcome{ErrorCode: "SUMMARY_RESULT_MISSING"})
	}
	sqlTx, ok := tx.Statement.ConnPool.(summary.Transaction)
	if !ok {
		return errors.New("summary completion requires an active SQL transaction")
	}
	_, err := outcome.Summary.Store(ctx, sqlTx, task.OwnerID, task.VersionID, task.ConfigSHA256)
	switch {
	case err == nil:
		return finishSucceeded(tx, task, now)
	case errors.Is(err, summary.ErrInputChanged), errors.Is(err, transcript.ErrNoTranscript):
		return finishFailed(tx, task, now, Outcome{ErrorCode: "SUMMARY_INPUT_CHANGED"})
	default:
		return err
	}
}
