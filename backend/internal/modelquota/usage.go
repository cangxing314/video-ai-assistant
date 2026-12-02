package modelquota

import (
	"context"
	"database/sql"
	"strings"
	"time"
	"unicode/utf8"
)

type Reservation struct {
	ID                string    `json:"id"`
	TaskID            string    `json:"task_id,omitempty"`
	RunID             string    `json:"run_id,omitempty"`
	ExecutionEpoch    uint64    `json:"execution_epoch,omitempty"`
	OwnerID           string    `json:"owner_id"`
	Model             string    `json:"model"`
	ProviderRequestID string    `json:"provider_request_id,omitempty"`
	EstimatedTokens   int64     `json:"estimated_tokens"`
	ReservedAt        time.Time `json:"reserved_at"`
}

func (m *Meter) Report(ctx context.Context, usage Usage, unknown bool) error {
	if unknown {
		usage.Tokens = nil
		return m.ledger.record(ctx, m.callID, "unknown", "estimated", usage)
	}
	source := "estimated"
	if usage.Tokens != nil && *usage.Tokens >= 0 {
		source = "provider"
	} else {
		usage.Tokens = nil
	}
	return m.ledger.record(ctx, m.callID, "settled", source, usage)
}

func (l *Ledger) Reconcile(ctx context.Context, id string, tokens int64, providerRequestID string) error {
	if tokens < 0 || utf8.RuneCountInString(providerRequestID) > 512 {
		return ErrUsageConflict
	}
	if err := l.Expire(ctx); err != nil {
		return err
	}
	return l.record(ctx, id, "settled", "reconciled", Usage{ProviderRequestID: providerRequestID, Tokens: &tokens})
}

func (l *Ledger) record(ctx context.Context, id, status, source string, usage Usage) error {
	return l.write(ctx, func(tx *sql.Tx) error {
		var current, providerID string
		var estimated int64
		var actual sql.NullInt64
		var storedSource sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT status, estimated_tokens, actual_tokens, usage_source, provider_request_id
			FROM model_call_reservations WHERE id = ? FOR UPDATE`, id).
			Scan(&current, &estimated, &actual, &storedSource, &providerID); err != nil {
			return err
		}
		previousProviderID := providerID
		incoming := strings.TrimSpace(usage.ProviderRequestID)
		if incoming != "" && utf8.ValidString(incoming) && utf8.RuneCountInString(incoming) <= 512 {
			providerID = incoming
		}
		if current == status {
			if current == "unknown" {
				// 巡检可能先把预占标成未知，迟到的响应头仍能补回供应商请求 ID。
				if previousProviderID == "" && providerID != "" {
					_, err := tx.ExecContext(ctx, `UPDATE model_call_reservations SET provider_request_id = ? WHERE id = ?`, providerID, id)
					return err
				}
				return nil
			}
			if storedSource.String == source && actual.Valid == (usage.Tokens != nil) &&
				(!actual.Valid || actual.Int64 == *usage.Tokens) {
				return nil
			}
			return ErrUsageConflict
		}
		if current == "settled" || (source == "reconciled" && current != "unknown") {
			return ErrUsageConflict
		}
		if _, err := tx.ExecContext(ctx, `UPDATE model_call_reservations
			SET status = ?, actual_tokens = ?, usage_source = ?, provider_request_id = ? WHERE id = ?`,
			status, usage.Tokens, source, providerID, id); err != nil {
			return err
		}
		tokens := estimated
		if usage.Tokens != nil {
			tokens = *usage.Tokens
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO usage_events (reservation_id,status,tokens,usage_source,recorded_at)
			VALUES (?,?,?,?,UTC_TIMESTAMP(6))`, id, status, tokens, source)
		return err
	})
}

func (l *Ledger) Expire(ctx context.Context) error {
	return l.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE model_call_reservations SET status = 'unknown', usage_source = 'estimated'
			WHERE status = 'reserved' AND deadline_at <= UTC_TIMESTAMP(6)`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO usage_events (reservation_id,status,tokens,usage_source,recorded_at)
			SELECT r.id,'unknown',r.estimated_tokens,'estimated',UTC_TIMESTAMP(6) FROM model_call_reservations r
			WHERE r.status = 'unknown' AND NOT EXISTS (SELECT 1 FROM usage_events e WHERE e.reservation_id = r.id AND e.status = 'unknown')`)
		return err
	})
}

func (l *Ledger) Unknown(ctx context.Context) ([]Reservation, error) {
	if err := l.Expire(ctx); err != nil {
		return nil, err
	}
	rows, err := l.db.QueryContext(ctx, `SELECT id, COALESCE(task_id,''), COALESCE(run_id,''), COALESCE(execution_epoch,0),
		owner_id, model, provider_request_id, estimated_tokens, reserved_at
		FROM model_call_reservations WHERE status = 'unknown' ORDER BY reserved_at, id LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	reservations := []Reservation{}
	for rows.Next() {
		var reservation Reservation
		if err := rows.Scan(&reservation.ID, &reservation.TaskID, &reservation.RunID, &reservation.ExecutionEpoch, &reservation.OwnerID, &reservation.Model,
			&reservation.ProviderRequestID, &reservation.EstimatedTokens, &reservation.ReservedAt); err != nil {
			return nil, err
		}
		reservations = append(reservations, reservation)
	}
	return reservations, rows.Err()
}
