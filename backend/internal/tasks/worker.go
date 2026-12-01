package tasks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/hibiken/asynq"

	"videoassistant/backend/internal/frames"
	"videoassistant/backend/internal/storage"
	"videoassistant/backend/internal/summary"
	"videoassistant/backend/internal/vision"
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
		asynq.Queue(QueueName), asynq.TaskID(delivery.EventID), asynq.MaxRetry(3), asynq.Timeout(10*time.Minute))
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
		if repo.modelLedger != nil {
			if err := repo.modelLedger.Expire(ctx); err != nil && ctx.Err() == nil {
				logger.Warn("model usage recovery failed", "error", err.Error())
			}
		}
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
	repo            *Repository
	files           *storage.Local
	logger          *slog.Logger
	inspectSubtitle func(io.Reader, string) Outcome
	inspectMP4      func(context.Context, string, []MediaTrack) Outcome
	summarizer      *summary.Client
	frameExtractor  frames.Extractor
	visionClient    *vision.Client
}

func NewWorker(repo *Repository, files *storage.Local, logger *slog.Logger, inspectSubtitle func(io.Reader, string) Outcome,
	inspectMP4 func(context.Context, string, []MediaTrack) Outcome) *Worker {
	return &Worker{repo: repo, files: files, logger: logger, inspectSubtitle: inspectSubtitle, inspectMP4: inspectMP4,
		frameExtractor: frames.NewExtractor("")}
}

func (w *Worker) WithSummaryClient(client *summary.Client) *Worker {
	configured := *w
	configured.summarizer = client
	return &configured
}

func (w *Worker) WithFrameExtractor(extractor frames.Extractor) *Worker {
	configured := *w
	configured.frameExtractor = extractor
	return &configured
}

func (w *Worker) WithVisionClient(client *vision.Client) *Worker {
	configured := *w
	configured.visionClient = client
	return &configured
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
		"worker_error_code", outcome.ErrorCode, "subtitle_cue_count", len(outcome.SubtitleCues))
	return nil
}

func (w *Worker) process(ctx context.Context, attempt Attempt) Outcome {
	if attempt.Stage == StageSummary {
		return w.processSummary(ctx, attempt)
	}
	if attempt.Stage == StageChapters || attempt.Stage == StageIllustratedNote {
		// The persisted transcript and frame evidence are read in the completion transaction.
		return Outcome{}
	}
	if attempt.Stage == StageVisualEvidence {
		return w.processVisualEvidence(ctx, attempt)
	}
	if attempt.Stage == StageFrameAnalysis {
		return w.processFrameAnalysis(ctx, attempt)
	}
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
		// 只有固定源校验通过后才读字幕。媒体类型沿用上传时保存的值。
		switch attempt.ContentType {
		case "application/x-subrip", "text/vtt", "video/mp4":
			return w.readSubtitles(ctx, attempt)
		default:
			return Outcome{}
		}
	case errors.Is(err, os.ErrNotExist):
		return Outcome{ErrorCode: "SOURCE_MISSING"}
	case errors.Is(err, storage.ErrSizeMismatch), errors.Is(err, storage.ErrDigestMismatch):
		return Outcome{ErrorCode: "SOURCE_INTEGRITY_MISMATCH"}
	default:
		return Outcome{ErrorCode: "SOURCE_READ_INTERRUPTED", Retryable: true}
	}
}

func (w *Worker) readSubtitles(ctx context.Context, attempt Attempt) Outcome {
	if ctx.Err() != nil {
		return Outcome{ErrorCode: "SOURCE_READ_INTERRUPTED", Retryable: true}
	}
	file, err := w.files.OpenSource(attempt.SourceKey)
	if errors.Is(err, os.ErrNotExist) {
		return Outcome{ErrorCode: "SOURCE_MISSING"}
	}
	if err != nil {
		return Outcome{ErrorCode: "SOURCE_READ_INTERRUPTED", Retryable: true}
	}
	defer file.Close()
	if attempt.ContentType == "video/mp4" {
		if w.inspectMP4 == nil {
			return Outcome{ErrorCode: "SUBTITLE_EXTRACTOR_UNAVAILABLE"}
		}
		return w.inspectMP4(ctx, file.Name(), attempt.SubtitleTracks)
	}
	return w.inspectSubtitle(file, attempt.ContentType)
}
