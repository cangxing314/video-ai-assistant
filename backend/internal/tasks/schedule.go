package tasks

import (
	"context"
	"errors"
	"slices"

	"gorm.io/gorm"

	"videoassistant/backend/internal/summary"
	"videoassistant/backend/internal/transcript"
)

// ScheduleSummary runs under the caller's version lock. The task and Outbox commit together.
func ScheduleSummary(ctx context.Context, tx *gorm.DB, client *summary.Client, owner, version string) error {
	if client == nil {
		return nil
	}
	var selection struct{ ProcessingConfig, AdditionalOptions []byte }
	err := tx.Table("video_versions AS vv").Select(`vv.processing_config,
		(SELECT JSON_ARRAYAGG(o.option_name) FROM version_processing_options o WHERE o.version_id = vv.id) AS additional_options`).
		Where("vv.id = ?", version).Take(&selection).Error
	if err != nil {
		return err
	}
	plan, err := ReadPlan(selection.ProcessingConfig, selection.AdditionalOptions)
	if err != nil || plan == nil {
		return err
	}
	if !slices.ContainsFunc(plan.Stages, func(stage PlannedStage) bool { return stage.Stage == StageSummary }) {
		return nil
	}
	var count int64
	err = tx.Table("processing_tasks").Where("owner_id = ? AND version_id = ? AND stage = ?", owner, version, StageSummary).Count(&count).Error
	if err != nil || count != 0 {
		return err
	}
	input, err := client.DescribeInput(ctx, tx.Statement.ConnPool, owner, version)
	if errors.Is(err, transcript.ErrNoTranscript) || errors.Is(err, summary.ErrTranscriptTooLarge) {
		return nil
	}
	if err != nil {
		return err
	}
	return enqueueStage(tx, owner, version, StageSummary, input.Key)
}
