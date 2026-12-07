package conversations

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"

	"videoassistant/backend/internal/agentservice"
	"videoassistant/backend/internal/modelquota"
	"videoassistant/backend/internal/summary"
	"videoassistant/backend/internal/weblookup"
)

type AgentExecution struct {
	Checkpoints redis.Cmdable
	Web         interface {
		Lookup(context.Context, string, func(context.Context) error) ([]weblookup.Page, string, error)
	}
	Model             *summary.Client
	Quota             *modelquota.Ledger
	RunModelCalls     int64
	EvaluationProfile string
	TranscriptContext bool
	LeaseDuration     time.Duration
	RenewInterval     time.Duration
	RunDeadline       time.Duration
	MaxEpochs         uint64
	Logger            *slog.Logger
}

const (
	maxAcceptedCheckpointBytes = 4 << 20
	defaultAgentLease          = 60 * time.Second
	defaultAgentDeadline       = 10 * time.Minute
	defaultAgentEpochs         = 3
)

func (e AgentExecution) leaseDuration() time.Duration {
	if e.LeaseDuration > 0 {
		return e.LeaseDuration
	}
	return defaultAgentLease
}

func (e AgentExecution) renewInterval() time.Duration {
	if e.RenewInterval > 0 {
		return e.RenewInterval
	}
	return e.leaseDuration() / 4
}

func (e AgentExecution) runDeadline() time.Duration {
	if e.RunDeadline > 0 {
		return e.RunDeadline
	}
	return defaultAgentDeadline
}

func (e AgentExecution) maxEpochs() uint64 {
	if e.MaxEpochs > 0 {
		return e.MaxEpochs
	}
	return defaultAgentEpochs
}

func checkpointKey(claim agentClaim, epoch uint64, digest string) string {
	return fmt.Sprintf("video-assistant:chat-checkpoint:v1:%s:%d:%s:%s", claim.ID, epoch, claim.GraphRevision, digest)
}

func (r *Repository) executeAgentAttempt(ctx context.Context, claim agentClaim, client *agentservice.Client) (agentservice.TextFactResult, error) {
	if claim.Kind == "evaluation" {
		_, snapshot, _, err := readRunSnapshot(r.db.WithContext(ctx), claim.OwnerID, claim.ID)
		if err != nil {
			return agentservice.TextFactResult{}, err
		}
		if snapshot.EvaluationProfile == "" || snapshot.EvaluationProfile != r.execution.EvaluationProfile {
			return agentservice.TextFactResult{}, ErrEvaluationRuntimeChanged
		}
	}
	result, restored := r.restoreAgentCheckpoint(ctx, claim)
	if claim.ExecutionEpoch > 1 {
		payload := `{"checkpoint":"restarted"}`
		if restored {
			payload = `{"checkpoint":"restored"}`
		}
		if err := r.recordAgentRecovery(ctx, claim, payload); err != nil {
			return agentservice.TextFactResult{}, err
		}
	}
	if !restored {
		var err error
		result, err = r.ExecuteAgentTextFact(ctx, claim.OwnerID, claim.ID, claim.ExecutionEpoch, client)
		if err != nil {
			return agentservice.TextFactResult{}, err
		}
	}
	if err := r.acceptAgentCheckpoint(ctx, claim, result); err != nil {
		return agentservice.TextFactResult{}, err
	}
	if err := r.enrichAgentResult(ctx, claim, &result); err != nil {
		return agentservice.TextFactResult{}, err
	}
	return result, nil
}

func (r *Repository) restoreAgentCheckpoint(ctx context.Context, claim agentClaim) (agentservice.TextFactResult, bool) {
	var result agentservice.TextFactResult
	if r.execution.Checkpoints == nil || claim.ExecutionEpoch < 2 {
		return result, false
	}
	var accepted struct {
		ExecutionEpoch           uint64
		AcceptedCheckpointSHA256 string `gorm:"column:accepted_checkpoint_sha256"`
	}
	db := r.db.WithContext(ctx)
	err := db.Table("run_attempts").Select("execution_epoch, accepted_checkpoint_sha256").
		Where("run_id = ? AND execution_epoch < ? AND graph_revision = ? AND accepted_checkpoint_sha256 IS NOT NULL",
			claim.ID, claim.ExecutionEpoch, claim.GraphRevision).Order("execution_epoch DESC").Take(&accepted).Error
	if err != nil {
		return result, false
	}
	key := checkpointKey(claim, accepted.ExecutionEpoch, accepted.AcceptedCheckpointSHA256)
	read, cancel := context.WithTimeout(ctx, time.Second)
	body, err := r.execution.Checkpoints.Get(read, key).Bytes()
	cancel()
	if err != nil || len(body) > maxAcceptedCheckpointBytes ||
		fmt.Sprintf("%x", sha256.Sum256(body)) != accepted.AcceptedCheckpointSHA256 ||
		json.Unmarshal(body, &result) != nil || result.RunID != claim.ID ||
		result.ExecutionEpoch != accepted.ExecutionEpoch || result.GraphRevision != claim.GraphRevision || result.Additions != nil {
		return result, false
	}
	result.ExecutionEpoch = claim.ExecutionEpoch
	err = db.Transaction(func(tx *gorm.DB) error {
		if err := requireAgentExecution(tx, claim.OwnerID, claim.ID, claim.ExecutionEpoch); err != nil {
			return err
		}
		_, snapshot, limits, err := readRunSnapshot(tx, claim.OwnerID, claim.ID)
		if err != nil {
			return err
		}
		return verifyTextFactResult(ctx, tx, claim.OwnerID, snapshot.Manifest, limits, result)
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	return result, err == nil
}

func (r *Repository) acceptAgentCheckpoint(ctx context.Context, claim agentClaim, result agentservice.TextFactResult) error {
	if r.execution.Checkpoints == nil {
		return nil
	}
	body, err := json.Marshal(result)
	if err != nil || len(body) > maxAcceptedCheckpointBytes {
		return err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(body))
	write, cancel := context.WithTimeout(ctx, time.Second)
	err = r.execution.Checkpoints.SetNX(write, checkpointKey(claim, claim.ExecutionEpoch, digest), body, 24*time.Hour).Err()
	cancel()
	if err != nil {
		return nil // The next attempt can repeat the read-only graph.
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, err := lockAgentExecution(tx, claim); err != nil {
			return err
		}
		run, snapshot, limits, err := readRunSnapshot(tx, claim.OwnerID, claim.ID)
		if err != nil {
			return err
		}
		if run.GraphRevision != claim.GraphRevision {
			return ErrRunExecutionChanged
		}
		if err := verifyTextFactResult(ctx, tx, claim.OwnerID, snapshot.Manifest, limits, result); err != nil {
			return err
		}
		return tx.Table("run_attempts").Where(
			"run_id = ? AND execution_epoch = ? AND status = 'running' AND accepted_checkpoint_sha256 IS NULL",
			claim.ID, claim.ExecutionEpoch).UpdateColumn("accepted_checkpoint_sha256", digest).Error
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
}

func (r *Repository) recordAgentRecovery(ctx context.Context, claim agentClaim, payload string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		seq, err := lockAgentExecution(tx, claim)
		if err != nil {
			return err
		}
		if err := tx.Table("runs").Where("id = ?", claim.ID).UpdateColumn("next_event_seq", seq+1).Error; err != nil {
			return err
		}
		return appendAgentEvent(tx, claim.ID, claim.ExecutionEpoch, seq, "run.retrying", payload)
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
}

func lockAgentExecution(tx *gorm.DB, claim agentClaim) (uint64, error) {
	var current struct{ NextEventSeq uint64 }
	err := tx.Raw("SELECT next_event_seq FROM runs WHERE id = ? AND owner_id = ? FOR UPDATE", claim.ID, claim.OwnerID).Row().Scan(&current.NextEventSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrRunExecutionChanged
	}
	if err != nil {
		return 0, err
	}
	return current.NextEventSeq, requireAgentExecution(tx, claim.OwnerID, claim.ID, claim.ExecutionEpoch)
}
