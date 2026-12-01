package ingest

import (
	"context"
	"encoding/json"
	"sort"

	"videoassistant/backend/internal/tasks"
)

const visibleVersionJoin = `video_versions AS vv ON vv.video_id = v.id
	AND (vv.id = v.active_version_id OR (v.active_version_id IS NULL AND vv.revision = 1))`

type videoView struct {
	Video
	VersionID                     *string
	TaskID, TaskStatus, TaskError string
	ProcessingConfig              []byte
	AdditionalOptions             []byte
	OtherTaskIDs                  []byte
	SourceMetadata                []byte
	SegmentCount                  int
	NoAudioTracks                 bool
}

func (r *Repository) video(ctx context.Context, owner, id string) (Video, error) {
	// 一次查询同时读取归属、任务、来源产物和字幕，避免读到两次提交间的状态。
	var view videoView
	err := r.db.WithContext(ctx).Table("videos AS v").
		Select(`v.id, v.title, v.source_kind, v.active_version_id, vv.id AS version_id, vv.processing_config,
			t.id AS task_id, t.status AS task_status, t.error_code AS task_error, a.metadata AS source_metadata,
			(SELECT JSON_ARRAYAGG(o.option_name) FROM version_processing_options o WHERE o.version_id = vv.id) AS additional_options,
			(SELECT JSON_ARRAYAGG(p.id) FROM processing_tasks p WHERE p.version_id = vv.id AND p.owner_id = v.owner_id AND p.stage <> ?) AS other_task_ids,
			COALESCE(JSON_LENGTH(m.metadata, '$.audio_tracks') = 0, FALSE) AS no_audio_tracks,
			(SELECT COUNT(*) FROM segments s WHERE s.version_id = vv.id AND s.modality = 'transcript') AS segment_count`, tasks.StagePrepare).
		Joins(`LEFT JOIN `+visibleVersionJoin).
		Joins(`LEFT JOIN processing_tasks AS t ON t.version_id = vv.id AND t.owner_id = v.owner_id AND t.stage = ?`, tasks.StagePrepare).
		Joins(`LEFT JOIN artifacts AS a ON a.version_id = vv.id AND a.kind = 'source_verified' AND a.logical_key = 'original'`).
		Joins(`LEFT JOIN artifacts AS m ON m.version_id = vv.id AND m.kind = 'source_media' AND m.logical_key = 'original'`).
		Where("v.id = ? AND v.owner_id = ? AND v.deleted_at IS NULL", id, owner).
		Order("t.created_at DESC, t.id DESC").Take(&view).Error
	if err != nil {
		return Video{}, found(err)
	}

	video := view.Video
	video.Capabilities = []string{}
	video.TaskIDs = []string{}
	if view.TaskID != "" {
		video.TaskIDs = append(video.TaskIDs, view.TaskID)
	}
	if len(view.OtherTaskIDs) > 0 {
		var taskIDs []string
		if err := json.Unmarshal(view.OtherTaskIDs, &taskIDs); err != nil {
			return Video{}, err
		}
		sort.Strings(taskIDs)
		video.TaskIDs = append(video.TaskIDs, taskIDs...)
	}
	if video.ActiveVersionID != nil {
		video.Status = "ready"
	} else {
		switch view.TaskStatus {
		case "":
			video.Status = queued
		case "succeeded":
			video.Status = "processing"
		default:
			video.Status = view.TaskStatus
		}
	}
	video.Transcript, err = view.transcriptSummary()
	if err != nil {
		return Video{}, err
	}
	video.ProcessingPlan, err = tasks.ReadPlan(view.ProcessingConfig, view.AdditionalOptions)
	return video, err
}

func (view videoView) transcriptSummary() (*TranscriptSummary, error) {
	if view.VersionID == nil {
		return nil, nil
	}
	var metadata struct {
		EmbeddedSubtitle *tasks.MediaTrack `json:"embedded_subtitle"`
		ASR              *tasks.ASRSource  `json:"asr"`
	}
	if len(view.SourceMetadata) > 0 {
		if err := json.Unmarshal(view.SourceMetadata, &metadata); err != nil {
			return nil, err
		}
	}
	summary := &TranscriptSummary{VersionID: *view.VersionID, SegmentCount: view.SegmentCount}
	switch {
	case view.SegmentCount > 0:
		summary.Status = "available"
		switch {
		case view.SourceKind == "subtitle":
			summary.Source = "subtitle_file"
		case metadata.EmbeddedSubtitle != nil:
			summary.Source = "embedded_subtitle"
			if metadata.EmbeddedSubtitle.Language != "und" {
				summary.Language = metadata.EmbeddedSubtitle.Language
			}
		case metadata.ASR != nil && metadata.ASR.Status == "transcribed":
			summary.Source, summary.Model = "asr", metadata.ASR.Model
			summary.Language, summary.Languages = metadata.ASR.Language, metadata.ASR.Languages
		}
	case view.TaskStatus == "failed":
		summary.Status, summary.Reason = "failed", view.TaskError
	case view.TaskStatus == "cancelled":
		summary.Status = "cancelled"
	case view.TaskStatus == "succeeded" || (view.TaskStatus == "" && view.ActiveVersionID != nil):
		summary.Status = "unavailable"
		var asrStatus string
		if metadata.ASR != nil {
			asrStatus = metadata.ASR.Status
		}
		switch {
		case asrStatus == "no_speech":
			summary.Reason = "no_speech"
		case asrStatus == "no_audio_track" || view.NoAudioTracks:
			summary.Reason = "no_audio_track"
		case asrStatus == "asr_not_configured":
			summary.Reason = "asr_not_configured"
		default:
			summary.Reason = "no_subtitle"
		}
	default:
		summary.Status = "pending"
	}
	return summary, nil
}
