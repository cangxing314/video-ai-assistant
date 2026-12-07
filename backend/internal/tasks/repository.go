package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"videoassistant/backend/internal/idempotency"
	"videoassistant/backend/internal/indexing"
	"videoassistant/backend/internal/modelquota"
	"videoassistant/backend/internal/observability"
	"videoassistant/backend/internal/storage"
	"videoassistant/backend/internal/summary"
	"videoassistant/backend/internal/vision"
)

const (
	StagePrepare = "ingest_prepare"
	StageSummary = "summary"
	EventType    = "ingest.requested"
	maxRetries   = 2
)

var (
	ErrNotFound     = errors.New("resource not found")
	ErrNotRetryable = errors.New("only failed processing tasks can be retried")
	ErrLeaseLost    = errors.New("task lease is no longer valid")
)

type Task struct {
	ID              string  `json:"id"`
	Stage           string  `json:"stage"`
	Status          string  `json:"status"`
	AttemptCount    uint64  `json:"attempt_count"`
	ErrorCode       *string `json:"error_code"`
	CancelRequested bool    `json:"cancel_requested"`
}

type taskRow struct {
	Task
	OwnerID        string
	VersionID      string
	ConfigSHA256   string
	DispatchID     *string
	ExecutionEpoch uint64
	RetryCount     uint
	LeaseExpiresAt *time.Time
	RequestID      *string
	IndexBuildID   *string
}

type Delivery struct {
	TaskID  string `json:"task_id"`
	EventID string `json:"event_id"`
}

type Attempt struct {
	Delivery
	ID           string
	Stage        string
	Epoch        uint64
	Number       uint64
	OwnerID      string
	VersionID    string
	InputKey     string
	SourceKey    string
	ContentType  string
	Digest       string
	Size         int64
	DurationMS   *int64
	RequestID    *string
	IndexBuildID *string
	// nil 表示旧版本尚未保存轨道清单，空列表表示已确认没有字幕轨。
	SubtitleTracks []MediaTrack
}

type Outcome struct {
	ErrorCode        string
	Retryable        bool
	SubtitleCues     []SubtitleCue
	EmbeddedSubtitle *MediaTrack
	ASR              *ASRSource
	Summary          *summary.Draft
	ChapterFrames    []chapterFrameDraft
	frameStore       *storage.Local
	FrameAnalysis    *vision.Result
	indexBuildID     string
	indexPublication *indexing.PublicationDraft
}

type ASRSource struct {
	Status     string      `json:"status"`
	Model      string      `json:"model,omitempty"`
	Language   string      `json:"language,omitempty"`
	Languages  []string    `json:"languages,omitempty"`
	AudioTrack *MediaTrack `json:"audio_track,omitempty"`
}

type MediaTrack struct {
	Index            int    `json:"index"`
	Codec            string `json:"codec,omitempty"`
	Language         string `json:"language,omitempty"`
	Default          bool   `json:"default"`
	PlatformSubtitle bool   `json:"platform_subtitle,omitempty"`
}

type SubtitleCue struct {
	StartMS int64
	EndMS   int64
	Text    string
}

type Repository struct {
	db             *gorm.DB
	summaryPlanner *summary.Client
	modelLedger    *modelquota.Ledger
	indexer        *indexing.TranscriptIndexer
}

func NewRepository(db *gorm.DB) *Repository { return &Repository{db: db} }

func (r *Repository) WithSummaryPlanner(client *summary.Client) *Repository {
	configured := *r
	configured.summaryPlanner = client
	return &configured
}

func (r *Repository) WithModelLedger(ledger *modelquota.Ledger) *Repository {
	configured := *r
	configured.modelLedger = ledger
	return &configured
}

func (r *Repository) WithTranscriptIndexer(indexer *indexing.TranscriptIndexer) *Repository {
	configured := *r
	configured.indexer = indexer
	return &configured
}

func CreateInitial(tx *gorm.DB, owner, version, digest string) error {
	return enqueueStage(tx, owner, version, StagePrepare, digest)
}

func enqueueStage(tx *gorm.DB, owner, version, stage, digest string) error {
	_, err := createStage(tx, owner, version, stage, digest)
	return err
}

func createStage(tx *gorm.DB, owner, version, stage, digest string) (string, error) {
	task, event := uuid.NewString(), uuid.NewString()
	if err := tx.Table("processing_tasks").Create(map[string]any{
		"id": task, "owner_id": owner, "version_id": version, "stage": stage,
		"config_sha256": digest, "dispatch_id": event, "request_id": observability.RequestID(tx.Statement.Context),
	}).Error; err != nil {
		return "", err
	}
	if err := insertEvent(tx, task, version, event); err != nil {
		return "", err
	}
	return task, recordTaskProgress(tx, version, task)
}

func insertEvent(tx *gorm.DB, task, version, event string) error {
	if err := tx.Table("outbox_events").Create(map[string]any{
		"id": event, "event_type": EventType, "aggregate_id": task,
		"payload": string(marshalJSON(map[string]string{"task_id": task, "version_id": version})),
	}).Error; err != nil {
		return err
	}
	return nil
}

func (r *Repository) Get(ctx context.Context, owner, id string) (Task, error) {
	var task Task
	err := visibleTasks(r.db.WithContext(ctx), owner).Select("t.*").Where("t.id = ?", id).Take(&task).Error
	return task, notFound(err)
}

func (r *Repository) Claim(ctx context.Context, delivery Delivery, lease time.Duration) (*Attempt, error) {
	var claimed *Attempt
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		task, err := lockTask(tx, delivery.TaskID)
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if task.Status != "queued" || task.DispatchID == nil || *task.DispatchID != delivery.EventID {
			return nil
		}
		now, err := databaseTime(tx)
		if err != nil {
			return err
		}
		source, err := sourceFor(tx, task)
		if err != nil {
			return err
		}
		if task.CancelRequested || source.DeletedAt != nil {
			return changeStatus(tx, task, "cancelled", "", map[string]any{"cancel_requested": true})
		}
		attempt := Attempt{Delivery: delivery, ID: uuid.NewString(), Stage: task.Stage, Epoch: task.ExecutionEpoch + 1, Number: task.AttemptCount + 1,
			OwnerID: task.OwnerID, VersionID: task.VersionID, SourceKey: source.SourceKey, ContentType: source.ContentType, Digest: source.Digest, Size: source.Size,
			DurationMS: source.DurationMS, RequestID: task.RequestID}
		if task.Stage == StageSummary || task.Stage == StageFrameAnalysis || isIndexStage(task.Stage) {
			attempt.InputKey = task.ConfigSHA256
		}
		attempt.IndexBuildID = task.IndexBuildID
		if task.Stage == StagePrepare && source.ContentType == "video/mp4" {
			attempt.SubtitleTracks, err = readSubtitleTracks(tx, task.VersionID, source)
			if err != nil {
				return err
			}
		}
		if err := changeStatus(tx, task, "running", "", map[string]any{
			"attempt_count": attempt.Number, "execution_epoch": attempt.Epoch,
			"lease_expires_at": now.Add(lease), "next_retry_at": nil,
		}); err != nil {
			return err
		}
		if err := tx.Table("task_attempts").Create(map[string]any{
			"id": attempt.ID, "task_id": task.ID, "attempt_no": attempt.Number,
			"execution_epoch": attempt.Epoch, "status": "running", "heartbeat_at": now,
		}).Error; err != nil {
			return err
		}
		claimed = &attempt
		return nil
	})
	return claimed, err
}

func (r *Repository) Renew(ctx context.Context, attempt Attempt, lease time.Duration) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		changed := tx.Table("processing_tasks").Where(`id = ? AND execution_epoch = ? AND status = 'running'
			AND cancel_requested = FALSE AND lease_expires_at > UTC_TIMESTAMP(6)`, attempt.TaskID, attempt.Epoch).
			Update("lease_expires_at", gorm.Expr("TIMESTAMPADD(MICROSECOND, ?, UTC_TIMESTAMP(6))", lease.Microseconds()))
		if changed.Error != nil {
			return changed.Error
		}
		if changed.RowsAffected != 1 {
			return ErrLeaseLost
		}
		return tx.Table("task_attempts").Where("id = ?", attempt.ID).
			Update("heartbeat_at", gorm.Expr("UTC_TIMESTAMP(6)")).Error
	})
}

func (r *Repository) Finish(ctx context.Context, attempt Attempt, outcome Outcome) error {
	if attempt.RequestID != nil {
		ctx = observability.WithRequestID(ctx, *attempt.RequestID)
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		ownerActive := true
		if attempt.Stage == StageSummary || attempt.Stage == StageChapters || attempt.Stage == StageVisualEvidence ||
			attempt.Stage == StageFrameAnalysis || attempt.Stage == StageIllustratedNote || attempt.Stage == StagePrepare || isIndexStage(attempt.Stage) {
			// 与取消和补选使用相同的加锁顺序。
			err := idempotency.LockOwner(tx, attempt.OwnerID)
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			ownerActive = err == nil
		}
		task, err := lockTask(tx, attempt.TaskID)
		if err != nil {
			return err
		}
		now, err := databaseTime(tx)
		if err != nil {
			return err
		}
		if !running(task) || task.ExecutionEpoch != attempt.Epoch || !task.LeaseExpiresAt.After(now) {
			return ErrLeaseLost
		}
		if task.Stage != attempt.Stage || task.OwnerID != attempt.OwnerID || task.VersionID != attempt.VersionID ||
			((task.Stage == StageSummary || task.Stage == StageFrameAnalysis || isIndexStage(task.Stage)) && task.ConfigSHA256 != attempt.InputKey) {
			return ErrLeaseLost
		}
		source, err := sourceFor(tx, task)
		if err != nil {
			return err
		}
		if task.CancelRequested || source.DeletedAt != nil || !ownerActive {
			if err := closeAttempt(tx, task, now, "cancelled", ""); err != nil {
				return err
			}
			return changeStatus(tx, task, "cancelled", "", map[string]any{"lease_expires_at": nil, "cancel_requested": true})
		}
		if task.Stage == StageSummary {
			return finishSummary(ctx, tx, task, now, outcome)
		}
		if task.Stage == StageChapters {
			return finishChapters(ctx, tx, task, now)
		}
		if task.Stage == StageVisualEvidence {
			return finishVisualEvidence(ctx, tx, task, now, source, outcome)
		}
		if task.Stage == StageFrameAnalysis {
			return finishFrameAnalysis(tx, task, now, outcome)
		}
		if task.Stage == StageIllustratedNote {
			return finishIllustratedNote(ctx, tx, task, now, outcome)
		}
		if isIndexStage(task.Stage) {
			return finishIndexStage(ctx, tx, task, now, outcome)
		}
		for _, cue := range outcome.SubtitleCues {
			if source.DurationMS == nil || cue.StartMS < 0 || cue.EndMS <= cue.StartMS || cue.EndMS > *source.DurationMS {
				switch {
				case outcome.ASR != nil:
					outcome = Outcome{ErrorCode: "INVALID_ASR_SUBTITLE"}
				case outcome.EmbeddedSubtitle != nil:
					outcome = Outcome{ErrorCode: "INVALID_EMBEDDED_SUBTITLE"}
				case source.ContentType == "text/vtt":
					outcome = Outcome{ErrorCode: "INVALID_VTT"}
				default:
					outcome = Outcome{ErrorCode: "INVALID_SRT"}
				}
				break
			}
		}
		if outcome.ErrorCode != "" {
			return finishFailed(tx, task, now, outcome)
		}
		metadata := struct {
			SizeBytes        int64       `json:"size_bytes"`
			EmbeddedSubtitle *MediaTrack `json:"embedded_subtitle,omitempty"`
			ASR              *ASRSource  `json:"asr,omitempty"`
		}{SizeBytes: source.Size, EmbeddedSubtitle: outcome.EmbeddedSubtitle, ASR: outcome.ASR}
		if err := tx.Table("artifacts").Clauses(clause.OnConflict{DoUpdates: []clause.Assignment{
			{Column: clause.Column{Name: "id"}, Value: clause.Column{Name: "id"}},
		}}).Create(map[string]any{
			"id": uuid.NewString(), "version_id": task.VersionID, "kind": "source_verified", "logical_key": "original",
			"object_key": source.SourceKey, "sha256": source.Digest,
			"metadata": string(marshalJSON(metadata)),
		}).Error; err != nil {
			return err
		}
		// 字幕和任务状态一起提交，写入失败时整次事务回滚。
		if len(outcome.SubtitleCues) > 0 {
			if err := insertSubtitleSegments(tx, task.VersionID, outcome.SubtitleCues); err != nil {
				return err
			}
		}
		if err := finishSucceeded(tx, task, now); err != nil {
			return err
		}
		if len(outcome.SubtitleCues) > 0 {
			return ScheduleSelectedOutputs(ctx, tx, r.summaryPlanner, r.indexer.Key(), task.OwnerID, task.VersionID)
		}
		return nil
	})
}

func insertSubtitleSegments(tx *gorm.DB, versionID string, cues []SubtitleCue) error {
	var source struct{ ID string }
	if err := tx.Table("artifacts").Select("id").
		Where("version_id = ? AND kind = 'source_verified' AND logical_key = 'original'", versionID).
		Take(&source).Error; err != nil {
		return err
	}
	segments := make([]map[string]any, 0, len(cues))
	for ordinal, cue := range cues {
		// 序号按照文件中的出现顺序从 0 编排，SRT 的原始编号可以跳号。
		segments = append(segments, map[string]any{
			"id": uuid.NewString(), "version_id": versionID, "modality": "transcript", "ordinal": ordinal,
			"start_ms": cue.StartMS, "end_ms": cue.EndMS, "content": cue.Text, "artifact_id": source.ID,
		})
	}
	return tx.Table("segments").CreateInBatches(segments, 200).Error
}

func lockTask(tx *gorm.DB, id string) (taskRow, error) {
	var task taskRow
	err := tx.Table("processing_tasks").Where("id = ?", id).
		Clauses(clause.Locking{Strength: "UPDATE"}).Take(&task).Error
	return task, notFound(err)
}

type sourceRow struct {
	SourceKey   string
	ContentType string
	Digest      string
	Size        int64
	DurationMS  *int64
	DeletedAt   *time.Time
}

func readSubtitleTracks(tx *gorm.DB, versionID string, source sourceRow) ([]MediaTrack, error) {
	var artifact struct{ Metadata []byte }
	err := tx.Table("artifacts").Select("metadata").
		Where("version_id = ? AND kind = 'source_media' AND logical_key = 'original' AND object_key = ? AND sha256 = ?",
			versionID, source.SourceKey, source.Digest).Take(&artifact).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var media struct {
		SubtitleTracks []MediaTrack `json:"subtitle_tracks"`
	}
	if err := json.Unmarshal(artifact.Metadata, &media); err != nil {
		return nil, err
	}
	return media.SubtitleTracks, nil
}

func sourceFor(tx *gorm.DB, task taskRow) (sourceRow, error) {
	var video struct {
		VideoID   string
		DeletedAt *time.Time
	}
	err := tx.Table("videos AS v").Select("v.id AS video_id, v.deleted_at").
		Joins("JOIN video_versions AS vv ON vv.video_id = v.id").
		Where("v.owner_id = ? AND vv.id = ?", task.OwnerID, task.VersionID).
		Clauses(clause.Locking{Strength: "UPDATE"}).Take(&video).Error
	if err != nil {
		return sourceRow{}, notFound(err)
	}
	source := sourceRow{DeletedAt: video.DeletedAt}
	if video.DeletedAt != nil || task.Stage == StageSummary || task.Stage == StageChapters ||
		task.Stage == StageFrameAnalysis || task.Stage == StageIllustratedNote || isIndexStage(task.Stage) {
		return source, nil
	}
	// A missing binding is handled by the worker as a permanent input error.
	err = tx.Table("video_version_sources AS s").Select("u.source_object_key AS source_key, u.content_type, vv.content_sha256 AS digest, u.size_bytes AS size, vv.duration_ms").
		Joins("JOIN upload_intents AS u ON u.id = s.upload_id").
		Joins("JOIN video_versions AS vv ON vv.id = s.version_id").
		Where("s.version_id = ? AND s.owner_id = ?", task.VersionID, task.OwnerID).Scan(&source).Error
	return source, err
}

func changeStatus(tx *gorm.DB, task taskRow, status, code string, fields map[string]any) error {
	fields["status"], fields["error_code"] = status, optionalCode(code)
	if err := tx.Table("processing_tasks").Where("id = ? AND owner_id = ?", task.ID, task.OwnerID).Updates(fields).Error; err != nil {
		return err
	}
	if err := recordTaskProgress(tx, task.VersionID, task.ID); err != nil {
		return err
	}
	if task.Stage != StagePrepare {
		return nil
	}
	return tx.Table("import_items").Where("owner_id = ? AND version_id = ?", task.OwnerID, task.VersionID).
		Updates(map[string]any{"status": status, "error_code": optionalCode(code)}).Error
}

func closeAttempt(tx *gorm.DB, task taskRow, now time.Time, status, code string) error {
	fields := map[string]any{"status": status, "finished_at": now}
	if code != "" {
		fields["error_detail"] = string(marshalJSON(map[string]string{"code": code}))
	}
	return tx.Table("task_attempts").Where("task_id = ? AND execution_epoch = ?", task.ID, task.ExecutionEpoch).Updates(fields).Error
}

func finishSucceeded(tx *gorm.DB, task taskRow, now time.Time) error {
	if err := closeAttempt(tx, task, now, "succeeded", ""); err != nil {
		return err
	}
	return changeStatus(tx, task, "succeeded", "", map[string]any{"lease_expires_at": nil})
}

func finishFailed(tx *gorm.DB, task taskRow, now time.Time, outcome Outcome) error {
	if err := closeAttempt(tx, task, now, "failed", outcome.ErrorCode); err != nil {
		return err
	}
	return failTask(tx, task, now, outcome)
}

func failTask(tx *gorm.DB, task taskRow, now time.Time, outcome Outcome) error {
	fields := map[string]any{"lease_expires_at": nil, "next_retry_at": nil}
	if !outcome.Retryable || task.RetryCount >= maxRetries {
		return changeStatus(tx, task, "failed", outcome.ErrorCode, fields)
	}
	fields["retry_count"] = task.RetryCount + 1
	fields["next_retry_at"] = now.Add((3 * time.Second) << task.RetryCount)
	return changeStatus(tx, task, "retry_wait", outcome.ErrorCode, fields)
}

func requeue(tx *gorm.DB, task taskRow, resetBudget bool) error {
	event := uuid.NewString()
	if err := insertEvent(tx, task.ID, task.VersionID, event); err != nil {
		return err
	}
	fields := map[string]any{"dispatch_id": event, "next_retry_at": nil, "lease_expires_at": nil}
	if resetBudget {
		fields["retry_count"] = 0
	}
	return changeStatus(tx, task, "queued", "", fields)
}

func databaseTime(db *gorm.DB) (time.Time, error) {
	var now time.Time
	err := db.Raw("SELECT UTC_TIMESTAMP(6)").Row().Scan(&now)
	return now, err
}

func running(task taskRow) bool {
	return (task.Status == "running" || task.Status == "cancel_requested") && task.LeaseExpiresAt != nil
}

func optionalCode(code string) any {
	if code == "" {
		return nil
	}
	return code
}

func notFound(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound
	}
	return err
}

func marshalJSON(value any) []byte {
	body, _ := json.Marshal(value)
	return body
}

func (r *Repository) Retry(ctx context.Context, owner, id, key string) (Task, error) {
	if err := idempotency.Validate(key); err != nil {
		return Task{}, err
	}
	const scope = "task.retry"
	digest := idempotency.Digest([]byte(id))
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := idempotency.LockOwner(tx, owner); err != nil {
			return notFound(err)
		}
		now, err := databaseTime(tx)
		if err != nil {
			return err
		}
		previous, err := idempotency.Lookup(tx, owner, scope, key, digest, now)
		if err != nil || previous != "" {
			return err
		}
		task, err := lockTask(tx, id)
		if err != nil {
			return err
		}
		if task.OwnerID != owner {
			return ErrNotFound
		}
		source, err := sourceFor(tx, task)
		if err != nil {
			return err
		}
		if source.DeletedAt != nil {
			return ErrNotFound
		}
		if task.Status != "failed" {
			return ErrNotRetryable
		}
		if err := requeue(tx, task, true); err != nil {
			return err
		}
		return idempotency.Remember(tx, owner, scope, key, digest, id, now)
	})
	if err != nil {
		return Task{}, err
	}
	return r.Get(ctx, owner, id)
}
