package config

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestLoadTextModelUsesConfiguredEndpointAndModel(t *testing.T) {
	file := filepath.Join(t.TempDir(), "missing.env")
	t.Setenv("TEXT_MODEL_BASE_URL", " http://127.0.0.1:11434/v1/ ")
	t.Setenv("TEXT_MODEL_API_KEY", "")
	t.Setenv("TEXT_MODEL_NAME", " fixture ")
	t.Setenv("TEXT_MODEL_GROUNDED_JSON_SCHEMA", "true")
	t.Setenv("TEXT_MODEL_GROUNDED_NO_THINK", "true")
	cfg, err := LoadTextModel(file)
	if err != nil || cfg.BaseURL != "http://127.0.0.1:11434/v1/" || cfg.Model != "fixture" || cfg.APIKey != "" ||
		!cfg.GroundedJSONSchema || !cfg.GroundedNoThink {
		t.Fatalf("unexpected text model config: %v", err)
	}
	t.Setenv("TEXT_MODEL_NAME", "")
	if _, err := LoadTextModel(file); err == nil || errors.Is(err, ErrTextModelNotConfigured) {
		t.Fatalf("expected an error for partial text model configuration, got %v", err)
	}
	t.Setenv("TEXT_MODEL_BASE_URL", "")
	if _, err := LoadTextModel(file); !errors.Is(err, ErrTextModelNotConfigured) {
		t.Fatalf("expected no text model configuration, got %v", err)
	}
}
