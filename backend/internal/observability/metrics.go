package observability

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
)

var durationBounds = [...]float64{0.05, 0.25, 1, 5, 15, 60, 300}

type stageMetrics struct {
	count, retries uint64
	sum            float64
	buckets        [len(durationBounds)]uint64
}

type modelMetrics struct {
	calls, timeouts uint64
}

type registry struct {
	mu     sync.Mutex
	stages map[string]stageMetrics
	models map[string]modelMetrics
}

var process = registry{stages: make(map[string]stageMetrics), models: make(map[string]modelMetrics)}

func ObserveAttempt(stage string, duration time.Duration, retry bool) {
	process.mu.Lock()
	defer process.mu.Unlock()
	item := process.stages[stage]
	seconds := duration.Seconds()
	item.count++
	item.sum += seconds
	if retry {
		item.retries++
	}
	for i, bound := range durationBounds {
		if seconds <= bound {
			item.buckets[i]++
		}
	}
	process.stages[stage] = item
}

func ObserveModelCall(ctx context.Context, operation string, err error) {
	var networkError net.Error
	timeout := errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &networkError) && networkError.Timeout())
	process.mu.Lock()
	item := process.models[operation]
	item.calls++
	if timeout {
		item.timeouts++
	}
	process.models[operation] = item
	process.mu.Unlock()
	if timeout {
		attrs := []slog.Attr{slog.String("operation", operation)}
		if requestID := RequestID(ctx); requestID != nil {
			attrs = append(attrs, slog.String("request_id", *requestID))
		}
		slog.LogAttrs(ctx, slog.LevelWarn, "model operation timed out", attrs...)
	}
}

// ServeMetrics starts a private listener. Each process owns its counters; only
// the API supplies the database for the shared queue gauges.
func ServeMetrics(address string, db *sql.DB, logger *slog.Logger) (func(), error) {
	if address == "" {
		return func() {}, nil
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, fmt.Errorf("listen for metrics: %w", err)
	}
	server := &http.Server{Handler: MetricsHandler(db, logger), ReadHeaderTimeout: 2 * time.Second, WriteTimeout: 4 * time.Second}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("metrics listener stopped", "error", err.Error())
		}
	}()
	return func() { _ = server.Close() }, nil
}

func MetricsHandler(db *sql.DB, logger *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		var body bytes.Buffer
		if db != nil {
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			if err := writeQueueMetrics(ctx, &body, db); err != nil {
				logger.Warn("queue metrics unavailable", "error_type", fmt.Sprintf("%T", err))
				http.Error(w, "queue metrics unavailable", http.StatusServiceUnavailable)
				return
			}
		}
		process.write(&body)
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write(body.Bytes())
	})
	return mux
}

func (metrics *registry) write(out *bytes.Buffer) {
	metrics.mu.Lock()
	defer metrics.mu.Unlock()
	fmt.Fprintln(out, "# TYPE video_stage_duration_seconds histogram")
	fmt.Fprintln(out, "# TYPE video_stage_retries_total counter")
	stages := make([]string, 0, len(metrics.stages))
	for stage := range metrics.stages {
		stages = append(stages, stage)
	}
	slices.Sort(stages)
	for _, stage := range stages {
		item := metrics.stages[stage]
		for i, bound := range durationBounds {
			fmt.Fprintf(out, "video_stage_duration_seconds_bucket{stage=%q,le=\"%g\"} %d\n", stage, bound, item.buckets[i])
		}
		fmt.Fprintf(out, "video_stage_duration_seconds_bucket{stage=%q,le=\"+Inf\"} %d\n", stage, item.count)
		fmt.Fprintf(out, "video_stage_duration_seconds_sum{stage=%q} %g\n", stage, item.sum)
		fmt.Fprintf(out, "video_stage_duration_seconds_count{stage=%q} %d\n", stage, item.count)
	}
	for _, stage := range stages {
		fmt.Fprintf(out, "video_stage_retries_total{stage=%q} %d\n", stage, metrics.stages[stage].retries)
	}
	operations := make([]string, 0, len(metrics.models))
	for operation := range metrics.models {
		operations = append(operations, operation)
	}
	slices.Sort(operations)
	fmt.Fprintln(out, "# TYPE video_model_calls_total counter")
	for _, operation := range operations {
		fmt.Fprintf(out, "video_model_calls_total{operation=%q} %d\n", operation, metrics.models[operation].calls)
	}
	fmt.Fprintln(out, "# TYPE video_model_timeouts_total counter")
	for _, operation := range operations {
		fmt.Fprintf(out, "video_model_timeouts_total{operation=%q} %d\n", operation, metrics.models[operation].timeouts)
	}
}

func writeQueueMetrics(ctx context.Context, out *bytes.Buffer, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, `
		SELECT 'processing', COUNT(*), MIN(created_at) FROM processing_tasks WHERE status IN ('queued', 'retry_wait')
		UNION ALL
		SELECT 'dispatch', COUNT(*), MIN(created_at) FROM outbox_events
			WHERE event_type = 'ingest.requested' AND status IN ('pending', 'dispatching')
		UNION ALL
		SELECT 'chat', COUNT(*), MIN(created_at) FROM runs WHERE kind = 'chat' AND status = 'queued'
		UNION ALL
		SELECT 'evaluation', COUNT(*), MIN(created_at) FROM runs WHERE kind = 'evaluation' AND status = 'queued'`)
	if err != nil {
		return err
	}
	defer rows.Close()
	fmt.Fprintln(out, "# TYPE video_queue_waiting gauge")
	var ages strings.Builder
	fmt.Fprintln(&ages, "# TYPE video_queue_oldest_seconds gauge")
	now := time.Now()
	for rows.Next() {
		var queue string
		var count int64
		var oldest sql.NullTime
		if err := rows.Scan(&queue, &count, &oldest); err != nil {
			return err
		}
		age := float64(0)
		if oldest.Valid {
			age = max(0, now.Sub(oldest.Time).Seconds())
		}
		fmt.Fprintf(out, "video_queue_waiting{queue=%q} %d\n", queue, count)
		fmt.Fprintf(&ages, "video_queue_oldest_seconds{queue=%q} %g\n", queue, age)
	}
	out.WriteString(ages.String())
	return rows.Err()
}
