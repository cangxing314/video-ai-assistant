package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestModelKeySources(t *testing.T) {
	for _, names := range []struct{ key, file string }{
		{"ASR_MODEL_API_KEY", "ASR_MODEL_KEY_FILE"},
		{"TEXT_MODEL_API_KEY", "TEXT_MODEL_KEY_FILE"},
		{"EMBEDDING_API_KEY", "EMBEDDING_KEY_FILE"},
	} {
		t.Run(names.file, func(t *testing.T) {
			values := map[string]string{names.key: " fixture-key "}
			get := func(name string) string { return values[name] }
			if key, err := loadModelKey("", get, names.key, names.file); err != nil || key != "fixture-key" {
				t.Fatal("expected to load the existing environment key")
			}
			values[names.file] = "fixture.dpapi"
			if _, err := loadModelKey("", get, names.key, names.file); err == nil ||
				!strings.Contains(err.Error(), "configure only one") {
				t.Fatalf("expected conflicting key sources to be rejected, got %v", err)
			}
			delete(values, names.key)
			envFile := filepath.Join(t.TempDir(), ".env")
			if err := os.WriteFile(filepath.Join(filepath.Dir(envFile), "fixture.dpapi"), []byte("plaintext"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := loadModelKey(envFile, get, names.key, names.file); err == nil || !strings.HasPrefix(err.Error(), names.file+":") {
				t.Fatalf("expected invalid protected key to be rejected, got %v", err)
			}
		})
	}
}
