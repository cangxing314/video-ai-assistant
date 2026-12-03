package modelquota

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"

	"videoassistant/backend/internal/config"
)

const RequestTimeout = 2 * time.Minute

var (
	ErrQuotaExceeded = errors.New("model quota exceeded")
	ErrPendingUsage  = errors.New("execution has a call with unresolved usage")
	ErrAttemptLost   = errors.New("model call requires a current execution attempt")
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
	attemptID               string
	runID, stepKey          string
	epoch                   uint64
}

func (l *Ledger) ForRun(owner, run, step string, epoch uint64) *Meter {
	return &Meter{ledger: l, ownerID: owner, runID: run, stepKey: step, epoch: epoch, callID: uuid.NewString()}
}

func (l *Ledger) ForAttempt(owner, task, attempt string, epoch uint64) *Meter {
	return &Meter{ledger: l, ownerID: owner, taskID: task, attemptID: attempt, callID: attempt, epoch: epoch}
}

func (l *Ledger) ForTaskCall(owner, task, attempt string, epoch uint64) *Meter {
	return &Meter{ledger: l, ownerID: owner, taskID: task, attemptID: attempt, callID: uuid.NewString(), epoch: epoch}
}

type Usage struct {
	ProviderRequestID string
	Tokens            *int64
}

func (m *Meter) Reserve(ctx context.Context, model string, estimate int64) (string, error) {
	if estimate < 1 {
		return "", ErrQuotaExceeded
	}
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
		if m.runID != "" {
			return m.reserveRun(ctx, tx, model, estimate)
		}
		var task string
		err = tx.QueryRowContext(ctx, `SELECT p.id FROM processing_tasks p JOIN task_attempts a ON a.task_id = p.id
			JOIN video_versions vv ON vv.id = p.version_id
			JOIN videos v ON v.id = vv.video_id AND v.owner_id = p.owner_id AND v.deleted_at IS NULL
			WHERE p.id = ? AND p.owner_id = ? AND p.status = 'running' AND p.cancel_requested = FALSE
			AND p.lease_expires_at > UTC_TIMESTAMP(6) AND a.id = ? AND p.execution_epoch = ?
			AND a.execution_epoch = p.execution_epoch AND a.status = 'running' FOR UPDATE`, m.taskID, owner, m.attemptID, m.epoch).Scan(&task)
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
		if err := m.checkAvailable(ctx, tx, estimate, true); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO model_call_reservations
			(id,task_id,task_attempt_id,owner_id,model,estimated_tokens,reserved_at,deadline_at)
			VALUES (?,?,?,?,?,?,UTC_TIMESTAMP(6),TIMESTAMPADD(SECOND,?,UTC_TIMESTAMP(6)))`,
			m.callID, task, m.attemptID, owner, model, estimate, int(RequestTimeout/time.Second))
		return err
	})
	return m.callID, err
}

func (m *Meter) reserveRun(ctx context.Context, tx *sql.Tx, model string, estimate int64) error {
	var maxCalls int64
	var kind string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(CAST(JSON_UNQUOTE(JSON_EXTRACT(r.limits, '$.model_calls')) AS UNSIGNED), ?), r.kind FROM runs r
		JOIN run_attempts a ON a.run_id = r.id AND a.execution_epoch = r.execution_epoch AND a.status = 'running'
		LEFT JOIN conversations c ON c.id = r.conversation_id AND c.owner_id = r.owner_id AND c.active_run_id = r.id
		LEFT JOIN note_proposals p ON r.kind = 'note' AND p.id = r.id AND p.status = 'generating'
		LEFT JOIN notes n ON n.id = p.note_id AND n.owner_id = r.owner_id
		LEFT JOIN video_illustrated_notes b ON b.id = n.illustrated_note_id AND b.version_id = r.version_id
		LEFT JOIN video_versions vv ON vv.id = b.version_id
		LEFT JOIN videos v ON v.id = vv.video_id AND v.owner_id = r.owner_id AND v.deleted_at IS NULL
		WHERE r.id = ? AND r.owner_id = ? AND r.execution_epoch = ?
		AND ((r.kind IN ('chat','evaluation') AND c.id IS NOT NULL) OR (r.kind = 'note' AND v.id IS NOT NULL))
		AND r.status = 'running' AND r.cancel_requested = FALSE AND r.lease_expires_at > UTC_TIMESTAMP(6) FOR UPDATE`,
		m.ledger.limits.RunCalls, m.runID, m.ownerID, m.epoch).Scan(&maxCalls, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAttemptLost
	}
	if err != nil {
		return err
	}
	var calls, blocked int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(step_key = ? AND
		(execution_epoch = ? OR status IN ('reserved', 'unknown') OR step_key = 'organizer:supplement')), 0)
		FROM model_call_reservations WHERE run_id = ?`, m.stepKey, m.epoch, m.runID).Scan(&calls, &blocked); err != nil {
		return err
	}
	if blocked > 0 {
		return ErrPendingUsage
	}
	if calls >= maxCalls {
		return ErrQuotaExceeded
	}
	if err := m.checkAvailable(ctx, tx, estimate, kind == "evaluation"); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO model_call_reservations
		(id,run_id,execution_epoch,step_key,owner_id,model,estimated_tokens,reserved_at,deadline_at)
		VALUES (?,?,?,?,?,?,?,UTC_TIMESTAMP(6),TIMESTAMPADD(SECOND,?,UTC_TIMESTAMP(6)))`,
		m.callID, m.runID, m.epoch, m.stepKey, m.ownerID, model, estimate, int(RequestTimeout/time.Second))
	return err
}

func (m *Meter) checkAvailable(ctx context.Context, tx *sql.Tx, estimate int64, background bool) error {
	var inflight, backgroundInflight, global, user int64
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(m.task_id IS NOT NULL OR COALESCE(r.kind = 'evaluation', FALSE)), 0)
		FROM model_call_reservations m LEFT JOIN runs r ON r.id = m.run_id
		WHERE m.status IN ('reserved','unknown') AND m.deadline_at > UTC_TIMESTAMP(6)`).Scan(&inflight, &backgroundInflight); err != nil {
		return err
	}
	limits := m.ledger.limits
	if inflight >= limits.Inflight || (background && backgroundInflight >= limits.Inflight-limits.InteractiveReserve) {
		return ErrQuotaExceeded
	}
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(COALESCE(actual_tokens,estimated_tokens)),0),
		COALESCE(SUM(IF(owner_id = ?,COALESCE(actual_tokens,estimated_tokens),0)),0)
		FROM model_call_reservations WHERE reserved_at >= UTC_DATE()`, m.ownerID).Scan(&global, &user); err != nil {
		return err
	}
	if estimate > limits.DailyTokens-global || estimate > limits.UserDailyTokens-user {
		return ErrQuotaExceeded
	}
	return nil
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
