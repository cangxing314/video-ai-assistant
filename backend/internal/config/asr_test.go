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
	t.Setenv("ASR_MODEL_KEY_FILE", "")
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

func TestLoadASRRejectsTwoKeySources(t *testing.T) {
	t.Setenv("ASR_MODEL_BASE_URL", "https://dashscope.aliyuncs.com/api/v1")
	t.Setenv("ASR_MODEL_NAME", "qwen-audio-3.1-asr-flash-filetrans")
	t.Setenv("ASR_MODEL_API_KEY", "fixture")
	t.Setenv("ASR_MODEL_KEY_FILE", "fixture.dpapi")
	if _, err := LoadASR(filepath.Join(t.TempDir(), ".env")); err == nil {
		t.Fatal("expected an error for multiple key sources")
	}
}
