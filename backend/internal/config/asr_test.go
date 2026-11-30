package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadASRReadsExistingProviderSettings(t *testing.T) {
	file := filepath.Join(t.TempDir(), ".env")
	content := "ASR_MODEL_BASE_URL=http://127.0.0.1:9000/v1\nASR_MODEL_NAME=file-model\n"
	if err := os.WriteFile(file, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ASR_MODEL_BASE_URL", "http://127.0.0.1:9001/v1")
	t.Setenv("ASR_MODEL_NAME", "runtime-model")
	t.Setenv("ASR_MODEL_API_KEY", "")
	cfg, err := LoadASR(file)
	if err != nil || cfg.BaseURL != "http://127.0.0.1:9001/v1" || cfg.Model != "runtime-model" || cfg.APIKey != "" {
		t.Fatalf("unexpected ASR settings: %v", err)
	}
	t.Setenv("ASR_MODEL_NAME", "")
	if _, err := LoadASR(file); err == nil {
		t.Fatal("expected an error for missing ASR model")
	}
	t.Setenv("ASR_MODEL_BASE_URL", "")
	if _, err := LoadASR(file); !errors.Is(err, ErrASRNotConfigured) {
		t.Fatalf("expected ASR to be unset, got %v", err)
	}
}
