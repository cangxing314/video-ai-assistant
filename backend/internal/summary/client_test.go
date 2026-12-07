package summary

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"videoassistant/backend/internal/observability"
)

func TestReadSummaryRequiresACompleteResponse(t *testing.T) {
	complete := `{"model":"fixture","choices":[{"finish_reason":"stop","message":{"content":"  一句话摘要。  "}}]}`
	result, err := readSummary(strings.NewReader(complete))
	if err != nil || result.model != "fixture" || result.text != "一句话摘要。" {
		t.Fatalf("unexpected summary %+v, %v", result, err)
	}
	for _, tc := range []struct{ name, body string }{
		{"truncated", `{"model":"fixture","choices":[{"finish_reason":"length","message":{"content":"半句话"}}]}`},
		{"empty", `{"model":"fixture","choices":[{"finish_reason":"stop","message":{"content":" "}}]}`},
		{"refused", `{"model":"fixture","choices":[{"finish_reason":"stop","message":{"content":"拒绝","refusal":"refused"}}]}`},
		{"missing model", `{"choices":[{"finish_reason":"stop","message":{"content":"摘要"}}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if result, err := readSummary(strings.NewReader(tc.body)); err == nil || result.model != "" || result.text != "" {
				t.Fatalf("expected a response error, got %+v, %v", result, err)
			}
		})
	}
}

func TestModelBodyTimeoutIsRecorded(t *testing.T) {
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer remote.Close()
	client, err := NewClient(remote.URL, "", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	if _, err := client.requestCompletion(ctx, "summarize", "caption", "", 16, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected body deadline, got %v", err)
	}
	recorder := httptest.NewRecorder()
	observability.MetricsHandler(nil, slog.Default()).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(recorder.Body.String(), "video_model_timeouts_total{operation=\"text\"} 1\n") {
		t.Fatalf("model timeout missing: %s", recorder.Body)
	}
}
