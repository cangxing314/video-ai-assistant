package tasks

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"videoassistant/backend/internal/idempotency"
)

func (r *Repository) Cancel(ctx context.Context, owner, id string) (Task, error) {
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := idempotency.LockOwner(tx, owner); err != nil {
			return notFound(err)
		}
		task, err := lockTask(tx, id)
		if err != nil {
			return err
		}
		if task.OwnerID != owner {
			return ErrNotFound
		}
		source, err := sourceFor(tx, task)
		if err != nil {
			return err
		}
		if source.DeletedAt != nil {
			return ErrNotFound
		}
		return cancelTask(tx, task)
	})
	if err != nil {
		return Task{}, err
	}
	return r.Get(ctx, owner, id)
}

func (r *Repository) CancelImport(ctx context.Context, owner, batch, item string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := idempotency.LockOwner(tx, owner); err != nil {
			return notFound(err)
		}
		var parent struct{ ID string }
		if err := tx.Table("import_batches").Select("id").Where("id = ? AND owner_id = ?", batch, owner).
			Take(&parent).Error; err != nil {
			return notFound(err)
		}
		var items []struct {
			ID        string
			VersionID *string
		}
		query := tx.Table("import_items").Select("id, version_id").Where("owner_id = ? AND batch_id = ?", owner, batch)
		if item != "" {
			query = query.Where("id = ?", item)
		}
		if err := query.Order("ordinal").Find(&items).Error; err != nil {
			return err
		}
		if item != "" && len(items) == 0 {
			return ErrNotFound
		}
		for _, entry := range items {
			if entry.VersionID == nil {
				if err := tx.Table("import_items").Where("id = ? AND status = 'awaiting_upload'", entry.ID).
					Updates(map[string]any{"status": "cancelled", "error_code": nil}).Error; err != nil {
					return err
				}
				continue
			}
			var pending []taskRow
			err := tx.Table("processing_tasks").Where("owner_id = ? AND version_id = ? AND status IN ?", owner, *entry.VersionID,
				[]string{"queued", "retry_wait", "running"}).Order("id").
				Clauses(clause.Locking{Strength: "UPDATE"}).Find(&pending).Error
			if err != nil {
				return notFound(err)
			}
			for _, task := range pending {
				if err := cancelTask(tx, task); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func cancelTask(tx *gorm.DB, task taskRow) error {
	switch task.Status {
	case "queued", "retry_wait":
		return changeStatus(tx, task, "cancelled", "", map[string]any{
			"cancel_requested": true, "next_retry_at": nil, "lease_expires_at": nil,
		})
	case "running":
		return changeStatus(tx, task, "cancel_requested", "", map[string]any{"cancel_requested": true})
	default:
		return nil
	}
}

func (r *Repository) Recover(ctx context.Context) error {
	var ids []string
	db := r.db.WithContext(ctx)
	if err := db.Table("processing_tasks").Where(`(status IN ('running','cancel_requested') AND lease_expires_at <= UTC_TIMESTAMP(6))
		OR (status = 'retry_wait' AND next_retry_at <= UTC_TIMESTAMP(6))`).Order("id").Limit(32).Pluck("id", &ids).Error; err != nil {
		return err
	}
	for _, id := range ids {
		if err := r.recoverTask(ctx, id); err != nil {
			return err
		}
	}
	return r.recoverDeliveries(ctx)
}

func (r *Repository) recoverTask(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		task, err := lockTask(tx, id)
		if err != nil {
			return err
		}
		now, err := databaseTime(tx)
		if err != nil {
			return err
		}
		if running(task) && !task.LeaseExpiresAt.After(now) {
			if task.CancelRequested {
				if err := closeAttempt(tx, task, now, "cancelled", ""); err != nil {
					return err
				}
				return changeStatus(tx, task, "cancelled", "", map[string]any{"lease_expires_at": nil})
			}
			if err := closeAttempt(tx, task, now, "failed", "LEASE_EXPIRED"); err != nil {
				return err
			}
			return failTask(tx, task, now, Outcome{ErrorCode: "LEASE_EXPIRED", Retryable: true})
		}
		if task.Status == "retry_wait" {
			var due int
			if err := tx.Raw("SELECT COUNT(*) FROM processing_tasks WHERE id = ? AND next_retry_at <= UTC_TIMESTAMP(6)", id).
				Row().Scan(&due); err != nil {
				return err
			}
			if due == 1 {
				return requeue(tx, task, false)
			}
		}
		return nil
	})
}

func (r *Repository) recoverDeliveries(ctx context.Context) error {
	var ids []string
	db := r.db.WithContext(ctx)
	where := `o.status = 'dispatched' AND o.next_retry_at <= UTC_TIMESTAMP(6) AND p.status = 'queued'`
	if err := db.Table("outbox_events AS o").Joins("JOIN processing_tasks AS p ON p.dispatch_id = o.id").
		Where(where).Order("o.next_retry_at, o.id").Limit(32).Pluck("o.id", &ids).Error; err != nil {
		return err
	}
	for _, id := range ids {
		if err := db.Exec(`UPDATE outbox_events AS o JOIN processing_tasks AS p ON p.dispatch_id = o.id
			SET o.status = 'pending', o.next_retry_at = UTC_TIMESTAMP(6)
			WHERE o.id = ? AND `+where, id).Error; err != nil {
			return err
		}
	}
	return nil
}

func (r *Repository) currentDelivery(ctx context.Context, delivery Delivery) (bool, *string, error) {
	var task struct{ RequestID *string }
	err := r.db.WithContext(ctx).Table("processing_tasks").Select("request_id").
		Where("id = ? AND dispatch_id = ? AND status = 'queued'", delivery.TaskID, delivery.EventID).Take(&task).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil, nil
	}
	return err == nil, task.RequestID, err
}

type OutboxClaim struct {
	Delivery
	generation uint64
}

func (r *Repository) ClaimOutbox(ctx context.Context, lease time.Duration) (*OutboxClaim, error) {
	var claimed *OutboxClaim
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row struct {
			ID, AggregateID string
			AttemptCount    uint64
		}
		err := tx.Table("outbox_events").Where(`event_type = ? AND status IN ('pending','dispatching')
			AND next_retry_at <= UTC_TIMESTAMP(6)`, EventType).Order("next_retry_at, id").
			Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).Take(&row).Error
		if err == gorm.ErrRecordNotFound {
			return nil
		}
		if err != nil {
			return err
		}
		claimed = &OutboxClaim{Delivery: Delivery{TaskID: row.AggregateID, EventID: row.ID}, generation: row.AttemptCount + 1}
		return tx.Table("outbox_events").Where("id = ?", row.ID).Updates(map[string]any{
			"status": "dispatching", "attempt_count": claimed.generation,
			"next_retry_at": gorm.Expr("TIMESTAMPADD(MICROSECOND, ?, UTC_TIMESTAMP(6))", lease.Microseconds()),
		}).Error
	})
	return claimed, err
}

func (r *Repository) CompleteDispatch(ctx context.Context, event OutboxClaim, dispatched bool) error {
	fields := map[string]any{
		"status": "dispatched", "dispatched_at": gorm.Expr("UTC_TIMESTAMP(6)"),
		"next_retry_at": gorm.Expr("TIMESTAMPADD(SECOND, 90, UTC_TIMESTAMP(6))"),
	}
	if !dispatched {
		delay := min(30, 1<<min(event.generation-1, 5))
		fields = map[string]any{"status": "pending", "next_retry_at": gorm.Expr("TIMESTAMPADD(SECOND, ?, UTC_TIMESTAMP(6))", delay)}
	}
	return r.db.WithContext(ctx).Table("outbox_events").Where(`id = ? AND status = 'dispatching'
		AND attempt_count = ? AND next_retry_at > UTC_TIMESTAMP(6)`, event.EventID, event.generation).Updates(fields).Error
}
