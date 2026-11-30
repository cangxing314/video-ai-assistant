package config

import (
	"path/filepath"
	"testing"
)

func TestLoadTextModelUsesConfiguredEndpointAndModel(t *testing.T) {
	file := filepath.Join(t.TempDir(), "missing.env")
	t.Setenv("TEXT_MODEL_BASE_URL", " http://127.0.0.1:11434/v1/ ")
	t.Setenv("TEXT_MODEL_API_KEY", "")
	t.Setenv("TEXT_MODEL_NAME", " fixture ")
	cfg, err := LoadTextModel(file)
	if err != nil || cfg.BaseURL != "http://127.0.0.1:11434/v1/" || cfg.Model != "fixture" || cfg.APIKey != "" {
		t.Fatalf("unexpected text model config: %v", err)
	}
	t.Setenv("TEXT_MODEL_NAME", "")
	if _, err := LoadTextModel(file); err == nil {
		t.Fatal("expected missing model to be reported")
	}
}
