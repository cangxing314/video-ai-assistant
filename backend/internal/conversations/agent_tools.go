package conversations

import (
	"context"
	"errors"

	"gorm.io/gorm"

	"videoassistant/backend/internal/config"
	"videoassistant/backend/internal/indexing"
)

var ErrRunExecutionChanged = errors.New("the run does not have an active execution at this epoch")

// SearchAgentTranscript resolves the owner, scope and limits from the run and rechecks
// the active execution before vector searches and in the final evidence read snapshot.
func (r *Repository) SearchAgentTranscript(ctx context.Context, runID string, epoch uint64, query, milvus string,
	embedding *config.EmbeddingConfig,
) (ManifestTranscriptScopeResult, error) {
	db := r.db.WithContext(ctx)
	owner, err := activeRunOwner(db, runID, epoch)
	if err != nil {
		return ManifestTranscriptScopeResult{}, err
	}
	_, snapshot, limits, err := readRunSnapshot(db, owner, runID)
	if err != nil {
		return ManifestTranscriptScopeResult{}, err
	}
	check := func(tx *gorm.DB) error {
		current, err := activeRunOwner(tx, runID, epoch)
		if err != nil {
			return err
		}
		if current != owner {
			return ErrRunExecutionChanged
		}
		return nil
	}
	return r.searchManifestScopeTranscript(ctx, owner, snapshot.Manifest, limits.MemberLimit, indexing.TranscriptSearchOptions{
		MilvusEndpoint: milvus, Query: query, Limit: limits.HitsPerMember, Embedding: embedding,
	}, check)
}

func activeRunOwner(db *gorm.DB, runID string, epoch uint64) (string, error) {
	var run struct {
		OwnerID         string
		Status          string
		ExecutionEpoch  uint64
		CancelRequested bool
		ActiveRunID     *string
		LeaseCurrent    bool
	}
	err := db.Table("runs AS r").
		Select(`r.owner_id, r.status, r.execution_epoch, r.cancel_requested, c.active_run_id,
			(r.lease_expires_at IS NULL OR r.lease_expires_at > UTC_TIMESTAMP(6)) AS lease_current`).
		Joins("JOIN conversations AS c ON c.id = r.conversation_id AND c.owner_id = r.owner_id").
		Joins("JOIN users AS u ON u.id = r.owner_id AND u.status = 'active'").
		Where("r.id = ? AND r.kind = 'chat'", runID).Take(&run).Error
	if err != nil {
		return "", notFound(err)
	}
	if epoch == 0 || run.Status != "running" || run.ExecutionEpoch != epoch || run.CancelRequested || !run.LeaseCurrent ||
		run.ActiveRunID == nil || *run.ActiveRunID != runID {
		return "", ErrRunExecutionChanged
	}
	return run.OwnerID, nil
}
