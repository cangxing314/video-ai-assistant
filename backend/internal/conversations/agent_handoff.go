package conversations

import (
	"context"
	"database/sql"

	"gorm.io/gorm"

	"videoassistant/backend/internal/agentservice"
)

// AgentRunRequest loads the question and bounded scope of a persisted run.
func (r *Repository) AgentRunRequest(ctx context.Context, owner, runID string) (agentservice.RunRequest, error) {
	var handoff agentservice.RunRequest
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		run, snapshot, limits, err := readRunSnapshot(tx, owner, runID)
		if err != nil {
			return err
		}
		if _, err := readManifestMemberAccess(tx, owner, snapshot.Manifest); err != nil {
			return err
		}
		handoff = agentservice.RunRequest{
			RunID: run.ID, ExecutionEpoch: run.ExecutionEpoch, GraphRevision: run.GraphRevision,
			Question: snapshot.Question, ScopeManifestRef: run.ID, SearchLimits: agentservice.SearchLimits(limits),
			PlaybackMS: snapshot.PlaybackMS, PlaybackVideoID: snapshot.PlaybackVideoID, WebEnabled: snapshot.WebEnabled,
			VisualEnabled: snapshot.VisualEnabled,
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return agentservice.RunRequest{}, err
	}
	return handoff, nil
}
