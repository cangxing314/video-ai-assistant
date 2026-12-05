package config

import (
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestProtectedModelKeysInServiceConfig(t *testing.T) {
	dir := t.TempDir()
	const key = "test-protected-model-key"
	plain := []byte(key)
	input := windows.DataBlob{Size: uint32(len(plain)), Data: &plain[0]}
	var output windows.DataBlob
	if err := windows.CryptProtectData(&input, nil, nil, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &output); err != nil {
		t.Fatal(err)
	}
	defer windows.LocalFree(windows.Handle(uintptr(unsafe.Pointer(output.Data))))
	if err := os.WriteFile(filepath.Join(dir, "model.dpapi"), unsafe.Slice(output.Data, int(output.Size)), 0600); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(dir, ".env")
	const contents = `INTERNAL_SERVICE_TOKEN=test-service-token
TEXT_MODEL_BASE_URL=https://example.test/v1
TEXT_MODEL_NAME=summary-test
TEXT_MODEL_KEY_FILE=model.dpapi
EMBEDDING_BASE_URL=https://example.test/v1
EMBEDDING_MODEL_NAME=embedding-test
EMBEDDING_DIMENSION=1024
EMBEDDING_KEY_FILE=model.dpapi
ASR_MODEL_BASE_URL=https://example.test/api/v1
ASR_MODEL_NAME=asr-test
ASR_MODEL_KEY_FILE=model.dpapi
`
	if err := os.WriteFile(envFile, []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEXT_MODEL_API_KEY", "")
	t.Setenv("EMBEDDING_API_KEY", "")
	t.Setenv("ASR_MODEL_API_KEY", "")
	if cfg, err := LoadTextModel(envFile); err != nil || cfg.APIKey != key {
		t.Fatalf("summary did not load its protected key: %v", err)
	}
	if cfg, err := LoadEmbedding(envFile); err != nil || cfg.APIKey != key {
		t.Fatalf("manual indexing did not load its protected key: %v", err)
	}
	if cfg, enabled, err := LoadAutomaticIndex(envFile); err != nil || !enabled || cfg == nil || cfg.APIKey != key {
		t.Fatalf("automatic indexing did not load its protected key: %v", err)
	}
	if cfg, err := LoadAgentTools(envFile); err != nil || cfg.Embedding == nil || cfg.Embedding.APIKey != key {
		t.Fatalf("question answering did not load its protected key: %v", err)
	}
	if cfg, err := LoadASR(envFile); err != nil || cfg.APIKey != key {
		t.Fatalf("ASR did not load its protected key: %v", err)
	}
}
