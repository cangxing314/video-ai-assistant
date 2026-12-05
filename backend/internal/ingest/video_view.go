package ingest

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"

	"gorm.io/gorm"

	"videoassistant/backend/internal/indexing"
	"videoassistant/backend/internal/summary"
	"videoassistant/backend/internal/tasks"
	"videoassistant/backend/internal/transcript"
	"videoassistant/backend/internal/videos"
)

const visibleVersionJoin = videos.CurrentVersionJoin

type videoView struct {
	Video
	VersionID                     *string
	TaskID, TaskStatus, TaskError string
	ProcessingConfig              []byte
	AdditionalOptions             []byte
	OtherTasks                    []byte
	SourceMetadata                []byte
	SegmentCount                  int
	NoAudioTracks                 bool
	HasPlayback, HasChapters      bool
	HasSummary, HasPublishedIndex bool
	HasVisualEvidence, HasNote    bool
}

func (r *Repository) video(ctx context.Context, owner, id string) (Video, error) {
	var video Video
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		video, err = r.readVideoView(ctx, tx, owner, id)
		return err
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	return video, err
}

func (r *Repository) readVideoView(ctx context.Context, tx *gorm.DB, owner, id string) (Video, error) {
	var view videoView
	err := tx.Table("videos AS v").
		Select(`v.id, v.title, v.source_kind, v.active_version_id, vv.id AS version_id, vv.processing_config, vv.duration_ms,
			t.id AS task_id, t.status AS task_status, t.error_code AS task_error, a.metadata AS source_metadata,
			(SELECT JSON_ARRAYAGG(o.option_name) FROM version_processing_options o WHERE o.version_id = vv.id) AS additional_options,
			(SELECT JSON_ARRAYAGG(JSON_OBJECT('id', p.id, 'stage', p.stage, 'status', p.status, 'error_code', p.error_code,
				'created_at', DATE_FORMAT(p.created_at, '%Y-%m-%d %H:%i:%s.%f'))) FROM processing_tasks p
				WHERE p.version_id = vv.id AND p.owner_id = v.owner_id AND p.stage NOT IN (?, ?)) AS other_tasks,
			COALESCE(JSON_LENGTH(m.metadata, '$.audio_tracks') = 0, FALSE) AS no_audio_tracks,
			EXISTS (SELECT 1 FROM video_version_sources s JOIN upload_intents u ON u.id = s.upload_id AND u.owner_id = s.owner_id
				WHERE s.version_id = vv.id AND s.video_id = v.id AND s.owner_id = v.owner_id
				AND u.confirmed_video_id = v.id AND u.content_type = 'video/mp4' AND u.source_object_key IS NOT NULL) AS has_playback,
			EXISTS (SELECT 1 FROM video_chapter_outlines c WHERE c.version_id = vv.id) AS has_chapters,
			EXISTS (SELECT 1 FROM video_chapter_selections c WHERE c.version_id = vv.id) AS has_visual_evidence,
			EXISTS (SELECT 1 FROM video_illustrated_notes n WHERE n.version_id = vv.id) AS has_note,
			EXISTS (SELECT 1 FROM transcript_summaries ts WHERE ts.version_id = vv.id) AS has_summary,
			`+indexing.PublishedTranscriptExistsSQL("vv.id")+` AS has_published_index,
			(SELECT COUNT(*) FROM segments s WHERE s.version_id = vv.id AND s.modality = 'transcript') AS segment_count`, tasks.StagePrepare, tasks.StageFrameAnalysis).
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
	byStage := make(map[string]stageTask)
	if len(view.OtherTasks) > 0 {
		var taskRows []stageTask
		if err := json.Unmarshal(view.OtherTasks, &taskRows); err != nil {
			return Video{}, err
		}
		taskIDs := make([]string, 0, len(taskRows))
		for _, row := range taskRows {
			taskIDs = append(taskIDs, row.ID)
			prev := byStage[row.Stage]
			if row.CreatedAt > prev.CreatedAt || (row.CreatedAt == prev.CreatedAt && row.ID > prev.ID) {
				byStage[row.Stage] = row
			}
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
	if err != nil || video.Transcript == nil {
		return video, err
	}
	var summaryCurrent bool
	if view.HasSummary {
		_, err := summary.ReadLatestForVersion(ctx, tx.Statement.ConnPool, owner, video.Transcript.VersionID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) && !errors.Is(err, transcript.ErrNoTranscript) {
			return Video{}, err
		}
		summaryCurrent = err == nil
	}
	if view.HasPlayback {
		video.Capabilities = append(video.Capabilities, "playback")
	}
	if video.Transcript.Status == "available" {
		video.Capabilities = append(video.Capabilities, "text_search")
	}
	video.Products = view.productStates(video, byStage, summaryCurrent, r.summaryPlanner != nil, r.indexKey != "")
	return video, nil
}

type stageTask struct {
	tasks.Task
	CreatedAt string `json:"created_at"`
}

func (view videoView) productStates(video Video, byStage map[string]stageTask, summaryCurrent, summaryConfigured, indexConfigured bool) map[string]ProductState {
	selected := make(map[string]bool)
	if video.ProcessingPlan != nil {
		for _, stage := range video.ProcessingPlan.Stages {
			selected[stage.Stage] = true
		}
	}
	state := func(stage string, available, requiresText, requiresVideo bool) ProductState {
		task := byStage[stage].Task
		if available {
			return ProductState{Status: "available", TaskID: task.ID}
		}
		if task.ID != "" {
			if task.Status == "succeeded" {
				return ProductState{Status: "stale", TaskID: task.ID}
			}
			var reason string
			if task.ErrorCode != nil {
				reason = *task.ErrorCode
			}
			return ProductState{Status: task.Status, TaskID: task.ID, Reason: reason}
		}
		if !selected[stage] {
			return ProductState{Status: "not_selected"}
		}
		if requiresVideo && !view.HasPlayback {
			return ProductState{Status: "unavailable", Reason: "video_required"}
		}
		if requiresText && video.Transcript.Status != "available" {
			if video.Transcript.Status == "pending" {
				return ProductState{Status: "waiting", Reason: "transcript_pending"}
			}
			return ProductState{Status: "unavailable", Reason: "transcript_required", DependencyReason: video.Transcript.Reason}
		}
		return ProductState{Status: "planned"}
	}
	playback := ProductState{Status: "unavailable", Reason: "video_required"}
	if view.HasPlayback {
		playback = ProductState{Status: "available"}
	}
	transcriptState := ProductState{Status: video.Transcript.Status, Reason: video.Transcript.Reason, TaskID: view.TaskID}
	if transcriptState.Status == "pending" && view.TaskStatus != "" {
		transcriptState.Status = view.TaskStatus
	}
	summaryState := state(tasks.StageSummary, summaryCurrent, true, false)
	if summaryState.Status == "planned" && !summaryConfigured {
		summaryState = ProductState{Status: "unavailable", Reason: "summary_model_not_configured"}
	}
	if view.HasSummary && !summaryCurrent && summaryState.Status == "not_selected" {
		summaryState.Status = "stale"
	}
	indexState := state(tasks.StageIndexPublish, view.HasPublishedIndex, true, false)
	if indexState.Status == "planned" && byStage[tasks.StageIndexBuild].ID != "" && byStage[tasks.StageIndexBuild].Status != "succeeded" {
		indexState = state(tasks.StageIndexBuild, false, true, false)
	}
	if indexState.Status == "planned" && !indexConfigured {
		indexState = ProductState{Status: "unavailable", Reason: "index_provider_not_configured"}
	}
	chapters := state(tasks.StageChapters, view.HasChapters, true, false)
	visual := state(tasks.StageVisualEvidence, view.HasVisualEvidence, true, true)
	if visual.Status == "planned" && !view.HasChapters {
		visual = waitingFor(chapters, "chapters")
	}
	note := state(tasks.StageIllustratedNote, view.HasNote, true, selected[tasks.StageVisualEvidence])
	if note.Status == "planned" {
		if selected[tasks.StageVisualEvidence] && !view.HasVisualEvidence {
			note = waitingFor(visual, "visual_evidence")
		} else if !view.HasChapters {
			note = waitingFor(chapters, "chapters")
		}
	}
	return map[string]ProductState{
		"playback": playback, "transcript": transcriptState, "summary": summaryState,
		"chapters":         chapters,
		"key_points":       state("key_points", false, true, false),
		"qa_index":         indexState,
		"visual_evidence":  visual,
		"illustrated_note": note,
	}
}

func waitingFor(dependency ProductState, name string) ProductState {
	switch dependency.Status {
	case "failed", "cancelled", "unavailable", "stale":
		return ProductState{Status: "unavailable", Reason: name + "_required"}
	default:
		return ProductState{Status: "waiting", Reason: name + "_pending"}
	}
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
			if metadata.EmbeddedSubtitle.PlatformSubtitle {
				summary.Source = "platform_subtitle"
			}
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
