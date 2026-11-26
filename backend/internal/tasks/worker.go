package tasks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/hibiken/asynq"

	"videoassistant/backend/internal/storage"
)

const QueueName = "ingest"

type Broker struct {
	client    *asynq.Client
	inspector *asynq.Inspector
}

func NewBroker(options asynq.RedisClientOpt) *Broker {
	return &Broker{client: asynq.NewClient(options), inspector: asynq.NewInspector(options)}
}

func (b *Broker) Close() error { return errors.Join(b.client.Close(), b.inspector.Close()) }

func (b *Broker) Enqueue(ctx context.Context, delivery Delivery) error {
	_, err := b.client.EnqueueContext(ctx, asynq.NewTask(EventType, marshalJSON(delivery)),
		asynq.Queue(QueueName), asynq.TaskID(delivery.EventID), asynq.MaxRetry(3), asynq.Timeout(2*time.Minute))
	if !errors.Is(err, asynq.ErrTaskIDConflict) {
		return err
	}
	info, err := b.inspector.GetTaskInfo(QueueName, delivery.EventID)
	if err != nil {
		return err
	}
	if info.State == asynq.TaskStateArchived {
		return b.inspector.RunTask(QueueName, delivery.EventID)
	}
	return nil
}

type Publisher interface {
	Enqueue(context.Context, Delivery) error
}

func DispatchOne(ctx context.Context, repo *Repository, publisher Publisher) (bool, error) {
	event, err := repo.ClaimOutbox(ctx, 15*time.Second)
	if err != nil || event == nil {
		return false, err
	}
	allowed, err := repo.CurrentDelivery(ctx, event.Delivery)
	if err == nil && allowed {
		err = publisher.Enqueue(ctx, event.Delivery)
	}
	return true, errors.Join(err, repo.CompleteDispatch(ctx, *event, err == nil))
}

func RunMaintenance(ctx context.Context, repo *Repository, publisher Publisher, logger *slog.Logger) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := repo.Recover(ctx); err != nil && ctx.Err() == nil {
			logger.Warn("task recovery failed", "error", err.Error())
		}
		for range 16 {
			delivery, cancel := context.WithTimeout(ctx, 8*time.Second)
			worked, err := DispatchOne(delivery, repo, publisher)
			cancel()
			if err != nil {
				if ctx.Err() == nil {
					logger.Warn("outbox dispatch deferred", "error", err.Error())
				}
				break
			}
			if !worked {
				break
			}
		}
		select {
		case <-ctx.Done():
		case <-ticker.C:
		}
	}
}

type Worker struct {
	repo   *Repository
	files  *storage.Local
	logger *slog.Logger
}

func NewWorker(repo *Repository, files *storage.Local, logger *slog.Logger) *Worker {
	return &Worker{repo: repo, files: files, logger: logger}
}

func (w *Worker) ProcessTask(ctx context.Context, message *asynq.Task) error {
	var delivery Delivery
	if err := json.Unmarshal(message.Payload(), &delivery); err != nil ||
		uuid.Validate(delivery.TaskID) != nil || uuid.Validate(delivery.EventID) != nil {
		return asynq.SkipRetry
	}
	const lease = 20 * time.Second
	attempt, err := w.repo.Claim(ctx, delivery, lease)
	if err != nil || attempt == nil {
		return err
	}
	w.logger.Info("processing attempt started", "task_id", attempt.TaskID, "attempt_id", attempt.ID, "epoch", attempt.Epoch)
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(lease / 4)
		defer ticker.Stop()
		for {
			select {
			case <-work.Done():
				return
			case <-ticker.C:
				if err := w.repo.Renew(work, *attempt, lease); err != nil {
					cancel()
					return
				}
			}
		}
	}()
	outcome := w.process(work, *attempt)
	cancel()
	<-stopped
	finish, release := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer release()
	err = w.repo.Finish(finish, *attempt, outcome)
	if errors.Is(err, ErrLeaseLost) {
		w.logger.Info("attempt result discarded", "task_id", attempt.TaskID, "attempt_id", attempt.ID, "epoch", attempt.Epoch)
		return nil
	}
	if err != nil {
		w.logger.Error("attempt commit failed", "task_id", attempt.TaskID, "attempt_id", attempt.ID, "epoch", attempt.Epoch,
			"error", err.Error())
		return err
	}
	w.logger.Info("attempt recorded", "task_id", attempt.TaskID, "attempt_id", attempt.ID, "epoch", attempt.Epoch,
		"worker_error_code", outcome.ErrorCode)
	return nil
}

func (w *Worker) process(ctx context.Context, attempt Attempt) Outcome {
	if attempt.Stage != StagePrepare {
		return Outcome{ErrorCode: "UNSUPPORTED_STAGE"}
	}
	digest, err := hex.DecodeString(attempt.Digest)
	if attempt.Size <= 0 || err != nil || len(digest) != sha256.Size || attempt.SourceKey == "" {
		return Outcome{ErrorCode: "INVALID_SOURCE_BINDING"}
	}
	err = w.files.VerifySource(ctx, attempt.SourceKey, attempt.Size, digest)
	switch {
	case err == nil:
		return Outcome{}
	case errors.Is(err, os.ErrNotExist):
		return Outcome{ErrorCode: "SOURCE_MISSING"}
	case errors.Is(err, storage.ErrSizeMismatch), errors.Is(err, storage.ErrDigestMismatch):
		return Outcome{ErrorCode: "SOURCE_INTEGRITY_MISMATCH"}
	default:
		return Outcome{ErrorCode: "SOURCE_READ_INTERRUPTED", Retryable: true}
	}
}
