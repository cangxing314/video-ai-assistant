package summary

import (
	"strings"
	"testing"
)

func TestReadSummaryRequiresACompleteResponse(t *testing.T) {
	complete := `{"model":"fixture","choices":[{"finish_reason":"stop","message":{"content":"  一句话摘要。  "}}]}`
	model, text, err := readSummary(strings.NewReader(complete))
	if err != nil || model != "fixture" || text != "一句话摘要。" {
		t.Fatalf("unexpected summary %q %q, %v", model, text, err)
	}
	for _, tc := range []struct{ name, body string }{
		{"truncated", `{"model":"fixture","choices":[{"finish_reason":"length","message":{"content":"半句话"}}]}`},
		{"empty", `{"model":"fixture","choices":[{"finish_reason":"stop","message":{"content":" "}}]}`},
		{"refused", `{"model":"fixture","choices":[{"finish_reason":"stop","message":{"content":"拒绝","refusal":"refused"}}]}`},
		{"missing model", `{"choices":[{"finish_reason":"stop","message":{"content":"摘要"}}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if model, text, err := readSummary(strings.NewReader(tc.body)); err == nil || model != "" || text != "" {
				t.Fatalf("expected a response error, got %q %q, %v", model, text, err)
			}
		})
	}
}
