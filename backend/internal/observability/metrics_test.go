package observability

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMetricsDistinguishRetryTimeoutAndCancellation(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	ObserveAttempt("summary", 750*time.Millisecond, false)
	ObserveAttempt("summary", 2*time.Second, true)
	ctx := WithRequestID(t.Context(), "private-request-id")
	ObserveModelCall(ctx, "text", nil)
	ObserveModelCall(ctx, "text", fmt.Errorf("remote request: %w", context.DeadlineExceeded))
	ObserveModelCall(ctx, "text", context.Canceled)
	recorder := httptest.NewRecorder()
	MetricsHandler(nil, slog.Default()).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for _, line := range []string{
		"video_stage_duration_seconds_bucket{stage=\"summary\",le=\"1\"} 1\n",
		"video_stage_duration_seconds_count{stage=\"summary\"} 2\n",
		"video_stage_retries_total{stage=\"summary\"} 1\n",
		"video_model_calls_total{operation=\"text\"} 3\n",
		"video_model_timeouts_total{operation=\"text\"} 1\n",
	} {
		if !strings.Contains(recorder.Body.String(), line) {
			t.Fatalf("missing %s in %s", line, recorder.Body)
		}
	}
	if strings.Contains(recorder.Body.String(), "private-request-id") {
		t.Fatal("request ID must stay out of metrics")
	}
	if !strings.Contains(logs.String(), "request_id=private-request-id") {
		t.Fatalf("request ID missing from timeout log: %s", &logs)
	}
}
