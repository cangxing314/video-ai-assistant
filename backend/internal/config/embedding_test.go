package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadEmbeddingUsesFileAndEnvironment(t *testing.T) {
	for _, key := range []string{"EMBEDDING_BASE_URL", "EMBEDDING_API_KEY", "EMBEDDING_MODEL_NAME", "EMBEDDING_DIMENSION"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("EMBEDDING_BASE_URL=http://127.0.0.1:11434/v1\nEMBEDDING_MODEL_NAME=from-file\nEMBEDDING_DIMENSION=768\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EMBEDDING_MODEL_NAME", "from-environment")
	cfg, err := LoadEmbedding(path)
	want := EmbeddingConfig{BaseURL: "http://127.0.0.1:11434/v1", Model: "from-environment", Dimension: 768}
	if err != nil || cfg != want {
		t.Fatalf("LoadEmbedding() = %+v, %v; want %+v", cfg, err, want)
	}
	t.Setenv("EMBEDDING_DIMENSION", "0")
	if _, err := LoadEmbedding(path); err == nil || !strings.Contains(err.Error(), "EMBEDDING_DIMENSION") {
		t.Fatalf("expected dimension validation, got %v", err)
	}
}

func TestAutomaticIndexRequiresModelOrExplicitSyntheticMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	t.Setenv("EMBEDDING_BASE_URL", "")
	t.Setenv("EMBEDDING_MODEL_NAME", "")
	t.Setenv("EMBEDDING_DIMENSION", "")
	t.Setenv("EMBEDDING_API_KEY", "")
	t.Setenv("QA_INDEX_SYNTHETIC", "")
	if cfg, enabled, err := LoadAutomaticIndex(path); err != nil || enabled || cfg != nil {
		t.Fatalf("automatic indexing should start disabled: %v, %t, %v", cfg, enabled, err)
	}
	t.Setenv("QA_INDEX_SYNTHETIC", "true")
	if cfg, enabled, err := LoadAutomaticIndex(path); err != nil || !enabled || cfg != nil {
		t.Fatalf("explicit synthetic mode was unavailable: %v, %t, %v", cfg, enabled, err)
	}
	t.Setenv("EMBEDDING_MODEL_NAME", "configured")
	if _, _, err := LoadAutomaticIndex(path); err == nil {
		t.Fatal("partial model settings were accepted")
	}
	t.Setenv("EMBEDDING_BASE_URL", "http://127.0.0.1:11434/v1")
	t.Setenv("EMBEDDING_DIMENSION", "768")
	if cfg, enabled, err := LoadAutomaticIndex(path); err != nil || !enabled || cfg == nil || cfg.Model != "configured" {
		t.Fatalf("explicit model settings should take precedence: %v, %t, %v", cfg, enabled, err)
	}
}
