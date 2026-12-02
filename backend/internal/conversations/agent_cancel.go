package conversations

import (
	"context"
	"database/sql"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// CancelAgentRun fences the attempt and frees the conversation in one transaction.
func (r *Repository) CancelAgentRun(ctx context.Context, owner, id string) (AgentRunView, error) {
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return cancelAgentRun(tx, owner, id, "chat")
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return AgentRunView{}, err
	}
	return r.GetAgentRun(ctx, owner, id)
}

func CancelEvaluationRun(tx *gorm.DB, owner, id string) error {
	return cancelAgentRun(tx, owner, id, "evaluation")
}

func cancelAgentRun(tx *gorm.DB, owner, id, kind string) error {
	var row struct {
		Status, ConversationID       string
		ExecutionEpoch, NextEventSeq uint64
	}
	err := tx.Table("runs").Select("status, conversation_id, execution_epoch, next_event_seq").
		Where("id = ? AND owner_id = ? AND kind = ?", id, owner, kind).
		Clauses(clause.Locking{Strength: "UPDATE"}).Take(&row).Error
	if err != nil {
		return notFound(err)
	}
	_, snapshot, _, err := readRunSnapshot(tx, owner, id)
	if err != nil {
		return err
	}
	if _, err := readManifestMemberAccess(tx, owner, snapshot.Manifest); err != nil {
		return err
	}
	if row.Status != "queued" && row.Status != "running" {
		return nil
	}
	epoch, seq := row.ExecutionEpoch, row.NextEventSeq
	if row.Status == "running" {
		if err := appendAgentEvent(tx, id, epoch, seq, "run.cancel_requested", "{}"); err != nil {
			return err
		}
		seq++
		if err := finishAgentAttempt(tx, id, epoch, "cancelled"); err != nil {
			return err
		}
	}
	if err := tx.Table("runs").Where("id = ?", id).UpdateColumns(map[string]any{
		"status": "cancelled", "cancel_requested": true, "finished_at": gorm.Expr("UTC_TIMESTAMP(6)"),
		"lease_expires_at": nil, "next_event_seq": seq + 1,
	}).Error; err != nil {
		return err
	}
	if err := tx.Table("conversations").Where("id = ? AND active_run_id = ?", row.ConversationID, id).
		UpdateColumn("active_run_id", nil).Error; err != nil {
		return err
	}
	return appendAgentEvent(tx, id, epoch, seq, "run.cancelled", "{}")
}
