package modelquota

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"videoassistant/backend/internal/config"
)

const RequestTimeout = 2 * time.Minute

var (
	ErrQuotaExceeded = errors.New("model quota exceeded")
	ErrPendingUsage  = errors.New("task has a call with unresolved usage")
	ErrAttemptLost   = errors.New("model call requires a current task attempt")
	ErrUsageConflict = errors.New("reservation is not eligible for this settlement")
)

type Ledger struct {
	db     *sql.DB
	limits config.ModelQuotaConfig
}

func New(db *sql.DB, limits config.ModelQuotaConfig) *Ledger {
	return &Ledger{db: db, limits: limits}
}

type Meter struct {
	ledger                  *Ledger
	ownerID, taskID, callID string
	epoch                   uint64
}

func (l *Ledger) ForAttempt(owner, task, attempt string, epoch uint64) *Meter {
	return &Meter{ledger: l, ownerID: owner, taskID: task, callID: attempt, epoch: epoch}
}

type Usage struct {
	ProviderRequestID string
	Tokens            *int64
}

func (m *Meter) Reserve(ctx context.Context, model string, estimate int64) (string, error) {
	err := m.ledger.write(ctx, func(tx *sql.Tx) error {
		// 与任务取消保持相同的账号、任务加锁顺序。
		var owner string
		err := tx.QueryRowContext(ctx, `SELECT id FROM users WHERE id = ? AND status = 'active' FOR UPDATE`, m.ownerID).Scan(&owner)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrAttemptLost
		}
		if err != nil {
			return err
		}
		var task string
		err = tx.QueryRowContext(ctx, `SELECT p.id FROM processing_tasks p JOIN task_attempts a ON a.task_id = p.id
			WHERE p.id = ? AND p.owner_id = ? AND p.status = 'running' AND p.cancel_requested = FALSE
			AND p.lease_expires_at > UTC_TIMESTAMP(6) AND a.id = ? AND p.execution_epoch = ?
			AND a.execution_epoch = p.execution_epoch AND a.status = 'running' FOR UPDATE`, m.taskID, owner, m.callID, m.epoch).Scan(&task)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrAttemptLost
		}
		if err != nil {
			return err
		}
		var pending bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM model_call_reservations
			WHERE id = ? OR (task_id = ? AND status IN ('reserved','unknown')))`, m.callID, task).Scan(&pending); err != nil {
			return err
		}
		if pending {
			return ErrPendingUsage
		}
		var inflight, global, user int64
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM model_call_reservations
			WHERE status IN ('reserved','unknown') AND deadline_at > UTC_TIMESTAMP(6)`).Scan(&inflight); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(COALESCE(actual_tokens,estimated_tokens)),0),
			COALESCE(SUM(IF(owner_id = ?,COALESCE(actual_tokens,estimated_tokens),0)),0)
			FROM model_call_reservations WHERE reserved_at >= UTC_DATE()`, owner).Scan(&global, &user); err != nil {
			return err
		}
		limits := m.ledger.limits
		if inflight >= limits.Inflight || estimate > limits.DailyTokens-global || estimate > limits.UserDailyTokens-user {
			return ErrQuotaExceeded
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO model_call_reservations
			(id,task_id,owner_id,model,estimated_tokens,reserved_at,deadline_at)
			VALUES (?,?,?,?,?,UTC_TIMESTAMP(6),TIMESTAMPADD(SECOND,?,UTC_TIMESTAMP(6)))`,
			m.callID, task, owner, model, estimate, int(RequestTimeout/time.Second))
		return err
	})
	return m.callID, err
}

func (l *Ledger) write(ctx context.Context, action func(*sql.Tx) error) error {
	tx, err := l.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var guard int
	if err := tx.QueryRowContext(ctx, `SELECT id FROM model_quota_guard WHERE id = 1 FOR UPDATE`).Scan(&guard); err != nil {
		return err
	}
	if err := action(tx); err != nil {
		return err
	}
	return tx.Commit()
}
