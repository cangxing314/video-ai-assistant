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
