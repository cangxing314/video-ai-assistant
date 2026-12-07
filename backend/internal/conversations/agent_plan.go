package conversations

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"

	"videoassistant/backend/internal/modelquota"
	"videoassistant/backend/internal/summary"
)

var errPlanUnavailable = errors.New("model planning is not configured")

// PlanAgentRun keeps the planner inside Go's model budget: the Python agent only receives
// the validated plan, and the model call is recorded against this run and execution epoch.
func (r *Repository) PlanAgentRun(ctx context.Context, run string, epoch uint64, key string) (summary.Plan, error) {
	if r.execution.Model == nil || r.execution.Quota == nil {
		return summary.Plan{}, errPlanUnavailable
	}
	db := r.db.WithContext(ctx)
	owner, err := activeRunOwner(db, run, epoch)
	if err != nil {
		return summary.Plan{}, err
	}
	_, snapshot, _, err := readRunSnapshot(db, owner, run)
	if err != nil {
		return summary.Plan{}, err
	}
	visual := snapshot.VisualEnabled == nil || *snapshot.VisualEnabled
	step := fmt.Sprintf("coordinator:plan:%x", sha256.Sum256([]byte(key)))
	meter := r.execution.Quota.ForRun(owner, run, step, epoch)
	plan, err := r.execution.Model.Plan(ctx, snapshot.Question, visual, meter)
	if errors.Is(err, modelquota.ErrAttemptLost) {
		return summary.Plan{}, ErrRunExecutionChanged
	}
	return plan, err
}
