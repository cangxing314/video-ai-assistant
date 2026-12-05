package tasks

import (
	"context"
	"errors"

	"gorm.io/gorm"

	"videoassistant/backend/internal/summary"
	"videoassistant/backend/internal/transcript"
)

// ScheduleSelectedOutputs runs under the caller's version lock.
func ScheduleSelectedOutputs(ctx context.Context, tx *gorm.DB, client *summary.Client, indexKey, owner, version string) error {
	plan, err := readVersionPlan(tx, version)
	if err != nil {
		return err
	}
	if err := scheduleChapters(tx, owner, version, plan); err != nil {
		return err
	}
	if err := scheduleNoteAfterChapters(tx, owner, version, plan); err != nil {
		return err
	}
	if err := scheduleIndexBuild(tx, owner, version, indexKey, plan); err != nil {
		return err
	}
	if client == nil || !hasStage(plan, StageSummary) {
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

func readVersionPlan(tx *gorm.DB, version string) (*ProcessingPlan, error) {
	var selection struct{ ProcessingConfig, AdditionalOptions []byte }
	err := tx.Table("video_versions AS vv").Select(`vv.processing_config,
		(SELECT JSON_ARRAYAGG(o.option_name) FROM version_processing_options o WHERE o.version_id = vv.id) AS additional_options`).
		Where("vv.id = ?", version).Take(&selection).Error
	if err != nil {
		return nil, err
	}
	return ReadPlan(selection.ProcessingConfig, selection.AdditionalOptions)
}
