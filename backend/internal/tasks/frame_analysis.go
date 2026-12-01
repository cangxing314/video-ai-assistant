package tasks

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"time"

	"gorm.io/gorm"

	"videoassistant/backend/internal/frames"
	"videoassistant/backend/internal/modelquota"
	"videoassistant/backend/internal/vision"
)

const StageFrameAnalysis = "frame_analysis"

type FrameAnalysis struct {
	TaskID    string         `json:"task_id"`
	Kind      vision.Kind    `json:"kind"`
	Status    string         `json:"status"`
	ErrorCode *string        `json:"error_code,omitempty"`
	Result    *vision.Result `json:"result,omitempty"`
}

func ScheduleFrameAnalysis(tx *gorm.DB, owner string, frame frames.Frame, kind vision.Kind, inputKey string) (FrameAnalysis, error) {
	var existing struct {
		TaskID, Status string
		ErrorCode      *string
	}
	err := tx.Table("video_frame_analyses AS a").Select("a.task_id, t.status, t.error_code").
		Joins("JOIN processing_tasks AS t ON t.id = a.task_id AND t.owner_id = ? AND t.version_id = ?", owner, frame.VersionID).
		Where("a.frame_id = ? AND a.kind = ? AND a.input_key = ?", frame.ID, kind, inputKey).Take(&existing).Error
	if err == nil {
		return FrameAnalysis{TaskID: existing.TaskID, Kind: kind, Status: existing.Status, ErrorCode: existing.ErrorCode}, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return FrameAnalysis{}, err
	}
	taskID, err := createStage(tx, owner, frame.VersionID, StageFrameAnalysis, inputKey)
	if err != nil {
		return FrameAnalysis{}, err
	}
	err = tx.Exec("INSERT INTO video_frame_analyses (task_id, frame_id, kind, input_key) VALUES (?, ?, ?, ?)",
		taskID, frame.ID, kind, inputKey).Error
	return FrameAnalysis{TaskID: taskID, Kind: kind, Status: "queued"}, err
}

type frameAnalysisInput struct {
	frames.Frame
	Kind     vision.Kind
	InputKey string
}

func readAnalysisInput(db *gorm.DB, owner, version, task string) (frameAnalysisInput, error) {
	var input frameAnalysisInput
	err := db.Table("video_frame_analyses AS a").Select("f.*, a.kind, a.input_key").
		Joins("JOIN video_frames AS f ON f.id = a.frame_id").
		Joins("JOIN video_versions AS vv ON vv.id = f.version_id").
		Joins("JOIN videos AS v ON v.id = vv.video_id AND (v.active_version_id = vv.id OR (v.active_version_id IS NULL AND vv.revision = 1))").
		Joins("JOIN users AS u ON u.id = v.owner_id AND u.status = 'active'").
		Where("a.task_id = ? AND v.owner_id = ? AND f.version_id = ? AND v.deleted_at IS NULL", task, owner, version).
		Take(&input).Error
	return input, err
}

func (w *Worker) processFrameAnalysis(ctx context.Context, attempt Attempt) Outcome {
	if w.visionClient == nil {
		return Outcome{ErrorCode: "VISION_MODEL_NOT_CONFIGURED"}
	}
	if w.repo.modelLedger == nil {
		return Outcome{ErrorCode: "VISION_ACCOUNTING_UNAVAILABLE"}
	}
	input, err := readAnalysisInput(w.repo.db.WithContext(ctx), attempt.OwnerID, attempt.VersionID, attempt.TaskID)
	if err != nil || !input.Kind.Valid() || input.InputKey != attempt.InputKey ||
		w.visionClient.InputKey(input.Frame, input.Kind) != input.InputKey {
		return Outcome{ErrorCode: "FRAME_ANALYSIS_INPUT_CHANGED"}
	}
	file, err := w.files.OpenFrame(input.SHA256)
	if err != nil {
		return Outcome{ErrorCode: "FRAME_IMAGE_UNAVAILABLE"}
	}
	jpeg, err := io.ReadAll(io.LimitReader(file, frames.MaxImageBytes+1))
	closeErr := file.Close()
	if err != nil || closeErr != nil || len(jpeg) > frames.MaxImageBytes || fmt.Sprintf("%x", sha256.Sum256(jpeg)) != input.SHA256 {
		return Outcome{ErrorCode: "FRAME_IMAGE_UNAVAILABLE"}
	}
	ctx, cancel := context.WithTimeout(ctx, modelquota.RequestTimeout)
	defer cancel()
	meter := w.repo.modelLedger.ForAttempt(attempt.OwnerID, attempt.TaskID, attempt.ID, attempt.Epoch)
	result, err := w.visionClient.Analyze(ctx, input.Kind, jpeg, meter)
	switch {
	case err == nil:
		return Outcome{FrameAnalysis: &result}
	case errors.Is(err, modelquota.ErrQuotaExceeded):
		return Outcome{ErrorCode: "MODEL_QUOTA_EXCEEDED"}
	case errors.Is(err, vision.ErrResponseUnknown), errors.Is(err, modelquota.ErrPendingUsage):
		return Outcome{ErrorCode: "VISION_MODEL_RESPONSE_UNKNOWN"}
	case errors.Is(err, modelquota.ErrAttemptLost):
		return Outcome{ErrorCode: "FRAME_ANALYSIS_ATTEMPT_EXPIRED"}
	default:
		return Outcome{ErrorCode: "FRAME_ANALYSIS_FAILED"}
	}
}

func finishFrameAnalysis(tx *gorm.DB, task taskRow, now time.Time, outcome Outcome) error {
	if outcome.ErrorCode != "" {
		return finishFailed(tx, task, now, outcome)
	}
	input, err := readAnalysisInput(tx, task.OwnerID, task.VersionID, task.ID)
	if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && input.InputKey != task.ConfigSHA256) || outcome.FrameAnalysis == nil {
		return finishFailed(tx, task, now, Outcome{ErrorCode: "FRAME_ANALYSIS_INPUT_CHANGED"})
	}
	if err != nil {
		return err
	}
	write := tx.Exec("UPDATE video_frame_analyses SET result = ? WHERE task_id = ? AND result IS NULL",
		string(marshalJSON(outcome.FrameAnalysis)), task.ID)
	if write.Error != nil {
		return write.Error
	}
	if write.RowsAffected != 1 {
		return errors.New("frame analysis already has a published result")
	}
	return finishSucceeded(tx, task, now)
}
