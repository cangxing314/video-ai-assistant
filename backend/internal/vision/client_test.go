package vision

import (
	"encoding/json"
	"testing"
)

func TestDecodeStructuredVisionResults(t *testing.T) {
	tests := []struct {
		content          string
		kind             Kind
		text             string
		uncertain, valid bool
	}{
		{`{"text":"","uncertain":false}`, OCR, "", false, true},
		{`{"text":"证据 [?]","uncertain":false}`, OCR, "证据 [?]", true, true},
		{`{"text":"画面中的图表","uncertain":true}`, Describe, "画面中的图表", true, true},
		{`{"text":"","uncertain":false}`, Describe, "", false, false},
		{`{"text":"未知"}`, OCR, "", false, false},
		{`{"text":"未知","uncertain":false,"extra":true}`, OCR, "", false, false},
		{`{"text":"未知","uncertain":false} {}`, OCR, "", false, false},
	}
	for _, test := range tests {
		t.Run(test.content+string(test.kind), func(t *testing.T) {
			raw, err := json.Marshal(map[string]any{
				"id": "provider-1", "model": "fixture", "usage": map[string]int{"total_tokens": 29},
				"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]string{"content": test.content}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			result, usage, err := decodeResponse(raw, test.kind)
			if (err == nil) != test.valid || result.Text != test.text || result.Uncertain != test.uncertain ||
				usage.Tokens == nil || *usage.Tokens != 29 || usage.ProviderRequestID != "provider-1" {
				t.Fatalf("result=%+v usage=%+v error=%v", result, usage, err)
			}
		})
	}
}
