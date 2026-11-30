package indexing

import (
	"testing"

	"videoassistant/backend/internal/config"
)

func TestEmbeddingCollectionUsesVectorConfiguration(t *testing.T) {
	base := config.EmbeddingConfig{BaseURL: "https://provider.example/v1", Model: "model-alias", Dimension: 768}
	name := func(cfg config.EmbeddingConfig, model string) string {
		t.Helper()
		_, hash, err := describeEmbeddingConfig(cfg, model).encode()
		if err != nil {
			t.Fatal(err)
		}
		return embeddingCollectionPrefix + hash
	}
	collection := name(base, "model-a")
	updated := base
	updated.APIKey = "fixture-key"
	updated.BaseURL += "/"
	if name(updated, "model-a") != collection {
		t.Fatal("a key rotation or trailing slash should keep the same collection")
	}
	updated.Dimension = 1024
	if name(updated, "model-a") == collection || name(base, "model-b") == collection || collection == testCollection {
		t.Fatal("different vector configurations must use separate collections")
	}
}
