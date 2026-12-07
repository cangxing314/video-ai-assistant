package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"videoassistant/backend/internal/indexing"
	"videoassistant/backend/internal/observability"
	"videoassistant/backend/internal/videos"
)

var ErrEvaluationRuntimeChanged = errors.New("evaluation runtime differs from its frozen configuration")

func FreezeEvaluationAsset(tx *gorm.DB, owner, video string) (RetrievalMember, error) {
	var row retrievalMemberRow
	err := tx.Table("videos AS v").Select("v.id AS video_id, vv.id AS version_id, 1 AS position, p.build_id, p.revision AS publication_revision").
		Joins("JOIN "+videos.CurrentVersionJoin).
		Joins(indexing.PublishedTranscriptLeftJoinSQL("vv.id")).
		Where("v.owner_id = ? AND v.id = ? AND v.deleted_at IS NULL", owner, video).Take(&row).Error
	if err != nil {
		return RetrievalMember{}, notFound(err)
	}
	member := row.retrievalMember()
	return freezeFrameAnalyses(tx, owner, member)
}

func freezeFrameAnalyses(tx *gorm.DB, owner string, member RetrievalMember) (RetrievalMember, error) {
	analyses := make([]string, 0)
	if member.VersionID != nil {
		if err := observationQuery(tx, owner, *member.VersionID).Select("a.task_id").
			Order("a.task_id").Pluck("a.task_id", &analyses).Error; err != nil {
			return RetrievalMember{}, err
		}
	}
	member.FrameAnalyses = &analyses
	return member, nil
}

type EvaluationRunOptions struct {
	Profile, Graph, Question string
	Visual, Web              bool
	Search                   RunSearchLimits
	ModelCalls               int64
	Deadline                 time.Duration
}

// QueueEvaluationRun creates the same scoped tool handoff as chat in a separate worker queue.
func QueueEvaluationRun(tx *gorm.DB, owner string, asset RetrievalMember, options EvaluationRunOptions) (string, error) {
	conversation, id := uuid.NewString(), uuid.NewString()
	if err := tx.Table("conversations").Create(map[string]any{
		"id": conversation, "owner_id": owner, "video_id": asset.VideoID, "version_id": asset.VersionID,
		"scope_type": "video", "active_run_id": id,
	}).Error; err != nil {
		return "", err
	}
	if !options.Visual {
		empty := []string{}
		asset.FrameAnalyses = &empty
	}
	snapshot, err := json.Marshal(runSnapshot{
		Question: options.Question, WebEnabled: options.Web, VisualEnabled: &options.Visual, EvaluationProfile: options.Profile,
		Manifest: RetrievalManifest{ConversationID: conversation, ScopeType: "video", Members: []RetrievalMember{asset}},
	})
	if err != nil {
		return "", err
	}
	limits, err := json.Marshal(runLimits{Search: options.Search, ModelCalls: options.ModelCalls})
	if err != nil {
		return "", err
	}
	deadline := options.Deadline
	if deadline <= 0 {
		deadline = defaultAgentDeadline
	}
	err = tx.Table("runs").Create(map[string]any{
		"id": id, "owner_id": owner, "conversation_id": conversation, "version_id": asset.VersionID,
		"kind": "evaluation", "graph_revision": options.Graph, "input_snapshot": string(snapshot), "limits": string(limits),
		"request_id": observability.RequestID(tx.Statement.Context),
		"deadline_at": gorm.Expr("TIMESTAMPADD(SECOND, ?, UTC_TIMESTAMP(6))", int64(deadline.Seconds())),
	}).Error
	return id, err
}

// StartEvaluationTool records and limits tools for the three benchmark graphs. Chat keeps its existing behavior.
func (r *Repository) StartEvaluationTool(ctx context.Context, run string, epoch uint64, key, tool string) (func(error), error) {
	nop := func(error) {}
	db := r.db.WithContext(ctx)
	var row struct{ Kind string }
	if err := db.Table("runs").Select("kind").Where("id = ?", run).Take(&row).Error; err != nil {
		return nop, notFound(err)
	}
	if row.Kind != "evaluation" {
		return nop, nil
	}
	if !(tool == "transcript" && key == "research:fact-transcript" ||
		tool == "frames" && (key == "visual:frames" || key == "visual:conflict-follow-up") ||
		tool == "plan" && key == "coordinator:plan") {
		return nop, ErrInvalidRunInput
	}
	var id = uuid.NewString()
	err := db.Transaction(func(tx *gorm.DB) error {
		if _, err := activeRunOwner(tx.Clauses(clause.Locking{Strength: "UPDATE"}), run, epoch); err != nil {
			return err
		}
		var previous int64
		if err := tx.Table("run_steps").Where("run_id = ? AND execution_epoch = ? AND step_key = ?", run, epoch, key).
			Count(&previous).Error; err != nil {
			return err
		}
		if previous != 0 {
			return ErrRunExecutionChanged
		}
		return tx.Table("run_steps").Create(map[string]any{
			"id": id, "run_id": run, "execution_epoch": epoch, "step_key": key, "tool_name": tool, "status": "started",
		}).Error
	})
	if err != nil {
		return nop, err
	}
	start := time.Now()
	return func(err error) {
		status := "succeeded"
		if err != nil {
			status = "failed"
		}
		final, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_ = r.db.WithContext(final).Table("run_steps").Where("id = ?", id).
			Updates(map[string]any{"status": status, "duration_ms": time.Since(start).Milliseconds()}).Error
	}, nil
}
