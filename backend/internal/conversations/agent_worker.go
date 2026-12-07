package conversations

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"videoassistant/backend/internal/agentservice"
	"videoassistant/backend/internal/observability"
)

type agentClaim struct {
	ID, OwnerID, ConversationID, GraphRevision string
	Kind                                       string
	RequestID                                  *string
	ExecutionEpoch, NextEventSeq               uint64
	DeadlinePassed                             bool
}

// RunNextAgent claims one durable queued or expired chat run and processes one attempt.
func (r *Repository) RunNextAgent(ctx context.Context, client *agentservice.Client) (bool, error) {
	return r.runNextAgent(ctx, client, "chat")
}

func (r *Repository) RunNextEvaluation(ctx context.Context, client *agentservice.Client) (bool, error) {
	return r.runNextAgent(ctx, client, "evaluation")
}

func (r *Repository) runNextAgent(ctx context.Context, client *agentservice.Client, kind string) (bool, error) {
	claim := agentClaim{Kind: kind}
	terminated := false
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		err := tx.Table("runs AS r").Select(`r.id, r.owner_id, r.conversation_id, r.graph_revision, r.execution_epoch, r.next_event_seq, r.kind, r.request_id,
				(r.deadline_at IS NOT NULL AND r.deadline_at <= UTC_TIMESTAMP(6)) AS deadline_passed`).
			Joins("JOIN conversations AS c ON c.id = r.conversation_id AND c.active_run_id = r.id AND c.owner_id = r.owner_id").
			Where("r.kind = ? AND r.cancel_requested = FALSE AND (r.status = 'queued' OR (r.status = 'running' AND r.lease_expires_at <= UTC_TIMESTAMP(6)))", kind).
			Order("r.created_at, r.id").Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).Take(&claim).Error
		if err != nil {
			return err
		}
		if claim.ExecutionEpoch != 0 {
			if err := finishAgentAttempt(tx, claim.ID, claim.ExecutionEpoch, "lease_expired"); err != nil {
				return err
			}
		}
		if claim.DeadlinePassed || claim.ExecutionEpoch >= r.execution.maxEpochs() {
			terminated = true
			return terminateAgentRun(tx, claim)
		}
		claim.ExecutionEpoch++
		if err := tx.Table("runs").Where("id = ?", claim.ID).UpdateColumns(map[string]any{
			"execution_epoch": claim.ExecutionEpoch, "status": "running",
			"lease_expires_at": gorm.Expr("TIMESTAMPADD(MICROSECOND, ?, UTC_TIMESTAMP(6))", r.execution.leaseDuration().Microseconds()),
			"next_event_seq":   claim.NextEventSeq + 1,
		}).Error; err != nil {
			return err
		}
		if err := tx.Table("run_attempts").Create(map[string]any{
			"run_id": claim.ID, "execution_epoch": claim.ExecutionEpoch, "graph_revision": claim.GraphRevision,
		}).Error; err != nil {
			return err
		}
		return appendAgentEvent(tx, claim.ID, claim.ExecutionEpoch, claim.NextEventSeq, "run.started", "{}")
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if terminated {
		return true, nil
	}

	logger := r.execution.Logger
	if logger != nil {
		logger = logger.With("request_id", claim.RequestID, "run_id", claim.ID, "kind", claim.Kind,
			"graph_revision", claim.GraphRevision, "epoch", claim.ExecutionEpoch)
		logger.Info("agent attempt started")
	}
	started := time.Now()
	defer func() { observability.ObserveAttempt(kind, time.Since(started), claim.ExecutionEpoch > 1) }()
	attemptCtx, stop := r.watchAgentExecution(ctx, claim)
	defer stop()
	if claim.RequestID != nil {
		attemptCtx = observability.WithRequestID(attemptCtx, *claim.RequestID)
	}
	result, executionErr := r.executeAgentAttempt(attemptCtx, claim, client)
	if ctx.Err() != nil {
		if logger != nil {
			logger.Info("agent attempt interrupted", "duration_ms", time.Since(started).Milliseconds())
		}
		return true, ctx.Err()
	}
	if attemptCtx.Err() != nil || errors.Is(executionErr, ErrRunExecutionChanged) {
		if logger != nil {
			logger.Info("agent attempt interrupted", "duration_ms", time.Since(started).Milliseconds())
		}
		return true, nil
	}
	if executionErr != nil {
		err = r.finishAgentRun(ctx, claim, nil, executionErr)
	} else {
		err = r.finishAgentRun(ctx, claim, &result, nil)
		if errors.Is(err, agentservice.ErrInvalidRunResult) || errors.Is(err, ErrNotFound) {
			err = r.finishAgentRun(ctx, claim, nil, err)
		}
	}
	if errors.Is(err, ErrRunExecutionChanged) {
		if logger != nil {
			logger.Info("agent result discarded", "duration_ms", time.Since(started).Milliseconds())
		}
		return true, nil
	}
	if logger != nil {
		logger.Info("agent attempt ended", "duration_ms", time.Since(started).Milliseconds(),
			"execution_error_type", fmt.Sprintf("%T", executionErr), "commit_error_type", fmt.Sprintf("%T", err))
	}
	return true, err
}

func (r *Repository) finishAgentRun(ctx context.Context, claim agentClaim, result *agentservice.TextFactResult, cause error) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var run struct{ NextEventSeq uint64 }
		err := tx.Table("runs").Select("next_event_seq").
			Where(`id = ? AND owner_id = ? AND execution_epoch = ? AND status = 'running' AND cancel_requested = FALSE
				AND (lease_expires_at IS NULL OR lease_expires_at > UTC_TIMESTAMP(6))`,
				claim.ID, claim.OwnerID, claim.ExecutionEpoch).
			Clauses(clause.Locking{Strength: "UPDATE"}).Take(&run).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrRunExecutionChanged
		}
		if err != nil {
			return err
		}
		var conversation struct{ NextMessageSeq uint64 }
		err = tx.Table("conversations").Select("next_message_seq").
			Where("id = ? AND owner_id = ? AND active_run_id = ?", claim.ConversationID, claim.OwnerID, claim.ID).
			Clauses(clause.Locking{Strength: "UPDATE"}).Take(&conversation).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrRunExecutionChanged
		}
		if err != nil {
			return err
		}
		status, event, payload := "failed", "run.failed", `{"code":"AGENT_EXECUTION_FAILED"}`
		if claim.Kind == "evaluation" {
			switch {
			case errors.Is(cause, context.DeadlineExceeded):
				status, payload = "timed_out", `{"code":"EVALUATION_TIMEOUT"}`
			case errors.Is(cause, ErrEvaluationRuntimeChanged):
				payload = `{"code":"EVALUATION_RUNTIME_CHANGED"}`
			case errors.Is(cause, ErrNotFound):
				payload = `{"code":"EVALUATION_MATERIAL_UNAVAILABLE"}`
			}
		}
		if result != nil {
			current, snapshot, limits, err := readRunSnapshot(tx, claim.OwnerID, claim.ID)
			if err != nil {
				return err
			}
			if current.GraphRevision != result.GraphRevision || result.RunID != claim.ID || result.ExecutionEpoch != claim.ExecutionEpoch {
				return ErrRunExecutionChanged
			}
			if err := verifyTextFactResult(ctx, tx, claim.OwnerID, snapshot.Manifest, limits, *result); err != nil {
				return err
			}
			if err := verifyAgentAdditions(tx, claim.OwnerID, snapshot, *result); err != nil {
				return err
			}
			body, err := json.Marshal(result)
			if err != nil {
				return err
			}
			if err := tx.Table("generated_outputs").Create(map[string]any{
				"id": uuid.NewString(), "run_id": claim.ID, "kind": "chat_answer", "body": string(body),
			}).Error; err != nil {
				return err
			}
			status, event, payload = "succeeded", "run.completed", "{}"
			if result.Additions != nil && result.Additions.Incomplete() {
				status, event = "partially_succeeded", "run.partially_completed"
			}
			if result.Collaboration != nil {
				for _, report := range result.Collaboration.Roles {
					visualIncomplete := report.Role == "visual" && report.Status != "completed"
					singleIncomplete := result.GraphRevision == agentservice.EvalSingleRevision &&
						report.TaskID == "organize" && report.Limitation != nil && *report.Limitation == "frame_observations_incomplete"
					if visualIncomplete || singleIncomplete {
						status, event = "partially_succeeded", "run.partially_completed"
						break
					}
				}
			}
			for _, member := range result.Coverage.Members {
				if member.Status == "index_unavailable" {
					status, event = "partially_succeeded", "run.partially_completed"
					break
				}
			}
			if err := tx.Table("messages").Create(map[string]any{
				"id": uuid.NewString(), "conversation_id": claim.ConversationID, "run_id": claim.ID,
				"seq": conversation.NextMessageSeq, "role": "assistant", "body": renderAgentMessage(*result), "status": status,
			}).Error; err != nil {
				return err
			}
			conversation.NextMessageSeq++
		}
		if err := tx.Table("runs").Where("id = ?", claim.ID).UpdateColumns(map[string]any{
			"status": status, "finished_at": gorm.Expr("UTC_TIMESTAMP(6)"), "lease_expires_at": nil, "next_event_seq": run.NextEventSeq + 1,
		}).Error; err != nil {
			return err
		}
		if err := tx.Table("conversations").Where("id = ?", claim.ConversationID).
			UpdateColumns(map[string]any{"active_run_id": nil, "next_message_seq": conversation.NextMessageSeq}).Error; err != nil {
			return err
		}
		if err := finishAgentAttempt(tx, claim.ID, claim.ExecutionEpoch, status); err != nil {
			return err
		}
		return appendAgentEvent(tx, claim.ID, claim.ExecutionEpoch, run.NextEventSeq, event, payload)
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
}

func renderAgentMessage(result agentservice.TextFactResult) string {
	var parts []string
	if result.Answer != nil {
		parts = append(parts, result.Answer.Message)
		for _, item := range result.Answer.Excerpts {
			parts = append(parts, item.Text)
		}
	}
	if result.Collaboration != nil {
		for _, frame := range result.Collaboration.Frames {
			parts = append(parts, frame.Text)
		}
	}
	if extra := result.Additions; extra != nil {
		for _, source := range extra.WebSources {
			parts = append(parts, "网页依据｜"+source.Title+"\n"+source.Excerpt)
		}
		if extra.Supplement != "" {
			parts = append(parts, "模型补充｜"+extra.Supplement)
		}
		if extra.SupplementStatus == agentservice.SupplementInsufficientEvidence {
			parts = append(parts, "当前资料没有提供回答这个问题所需的信息。")
		}
		if extra.WebStatus == "failed" || extra.WebStatus == "unavailable" || extra.WebStatus == "no_results" {
			parts = append(parts, "未取得可引用的网页片段。")
		}
		if extra.SupplementStatus == "failed" || extra.SupplementStatus == "quota_limited" {
			parts = append(parts, "模型补充未完成。")
		}
	}
	if len(parts) == 0 {
		parts = append(parts, "本轮证据不足。")
	}
	return strings.Join(parts, "\n\n")
}

func finishAgentAttempt(tx *gorm.DB, run string, epoch uint64, status string) error {
	if err := tx.Table("run_web_searches").Where("run_id = ? AND execution_epoch = ? AND status = 'started'", run, epoch).
		UpdateColumn("status", status).Error; err != nil {
		return err
	}
	return tx.Table("run_attempts").Where("run_id = ? AND execution_epoch = ? AND status = 'running'", run, epoch).
		UpdateColumns(map[string]any{"status": status, "finished_at": gorm.Expr("UTC_TIMESTAMP(6)")}).Error
}

// terminateAgentRun ends a run that may no longer start another attempt. The expired attempt is already closed.
func terminateAgentRun(tx *gorm.DB, claim agentClaim) error {
	status, code := "failed", "AGENT_ATTEMPT_LIMIT_EXCEEDED"
	if claim.Kind == "evaluation" {
		status, code = "timed_out", "EVALUATION_ATTEMPT_LIMIT_EXCEEDED"
	}
	if claim.DeadlinePassed {
		code = "AGENT_DEADLINE_EXCEEDED"
		if claim.Kind == "evaluation" {
			code = "EVALUATION_DEADLINE_EXCEEDED"
		}
	}
	if err := tx.Table("runs").Where("id = ?", claim.ID).UpdateColumns(map[string]any{
		"status": status, "finished_at": gorm.Expr("UTC_TIMESTAMP(6)"),
		"lease_expires_at": nil, "next_event_seq": claim.NextEventSeq + 1,
	}).Error; err != nil {
		return err
	}
	if err := tx.Table("conversations").Where("id = ? AND active_run_id = ?", claim.ConversationID, claim.ID).
		UpdateColumn("active_run_id", nil).Error; err != nil {
		return err
	}
	return appendAgentEvent(tx, claim.ID, claim.ExecutionEpoch, claim.NextEventSeq, "run.failed", `{"code":"`+code+`"}`)
}

// renewAgentLease extends a lease that is still current. It never revives an expired or fenced attempt.
func (r *Repository) renewAgentLease(ctx context.Context, claim agentClaim, lease time.Duration) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		micros := lease.Microseconds()
		changed := tx.Table("runs").Where(`id = ? AND owner_id = ? AND execution_epoch = ? AND status = 'running' AND cancel_requested = FALSE
			AND lease_expires_at > UTC_TIMESTAMP(6) AND (deadline_at IS NULL OR deadline_at > UTC_TIMESTAMP(6))`,
			claim.ID, claim.OwnerID, claim.ExecutionEpoch).
			UpdateColumn("lease_expires_at", gorm.Expr(`CASE WHEN deadline_at IS NULL THEN TIMESTAMPADD(MICROSECOND, ?, UTC_TIMESTAMP(6))
				ELSE LEAST(TIMESTAMPADD(MICROSECOND, ?, UTC_TIMESTAMP(6)), deadline_at) END`, micros, micros))
		if changed.Error != nil {
			return changed.Error
		}
		if changed.RowsAffected != 1 {
			return ErrRunExecutionChanged
		}
		return tx.Table("run_attempts").Where("run_id = ? AND execution_epoch = ? AND status = 'running'", claim.ID, claim.ExecutionEpoch).
			UpdateColumn("heartbeat_at", gorm.Expr("UTC_TIMESTAMP(6)")).Error
	})
}

func (r *Repository) watchAgentExecution(ctx context.Context, claim agentClaim) (context.Context, func()) {
	attempt, cancel := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		probe := time.NewTicker(500 * time.Millisecond)
		defer probe.Stop()
		renew := time.NewTicker(r.execution.renewInterval())
		defer renew.Stop()
		for {
			select {
			case <-attempt.Done():
				return
			case <-probe.C:
				probeCtx, done := context.WithTimeout(attempt, time.Second)
				err := requireAgentExecution(r.db.WithContext(probeCtx), claim.OwnerID, claim.ID, claim.ExecutionEpoch)
				done()
				if errors.Is(err, ErrRunExecutionChanged) || errors.Is(err, ErrNotFound) {
					cancel()
					return
				}
			case <-renew.C:
				renewCtx, done := context.WithTimeout(attempt, time.Second)
				err := r.renewAgentLease(renewCtx, claim, r.execution.leaseDuration())
				done()
				if err != nil {
					cancel()
					return
				}
			}
		}
	}()
	return attempt, func() {
		cancel()
		<-stopped
	}
}

func appendAgentEvent(tx *gorm.DB, id string, epoch, seq uint64, event, payload string) error {
	return tx.Table("run_events").Create(map[string]any{
		"run_id": id, "execution_epoch": epoch, "seq": seq, "event_type": event, "payload": payload,
	}).Error
}

// RunAgentWorker polls persisted work. An expired lease can be reclaimed after shutdown.
func (r *Repository) RunAgentWorker(ctx context.Context, client *agentservice.Client, onError func(error)) {
	r.runAgentWorker(ctx, client, "chat", onError)
}

func (r *Repository) RunEvaluationWorker(ctx context.Context, client *agentservice.Client, onError func(error)) {
	r.runAgentWorker(ctx, client, "evaluation", onError)
}

func (r *Repository) runAgentWorker(ctx context.Context, client *agentservice.Client, kind string, onError func(error)) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		worked, err := r.runNextAgent(ctx, client, kind)
		if err != nil && ctx.Err() == nil {
			onError(err)
		}
		if !worked || err != nil {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}
}
