package summary

import (
	"strings"
	"testing"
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
