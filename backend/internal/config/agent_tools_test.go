package config

import "testing"

func TestAgentToolsLoadOnlyWhenServiceTokenIsConfigured(t *testing.T) {
	values := map[string]string{"INTERNAL_SERVICE_TOKEN": "CHANGE_ME", "MILVUS_PORT": "invalid"}
	get := func(key string) string { return values[key] }
	if tools, err := loadAgentTools("", get); err != nil || tools.Token != "" || tools.MilvusEndpoint != "" {
		t.Fatalf("placeholder should leave the tools disabled: %v", err)
	}
	values["INTERNAL_SERVICE_TOKEN"] = "test-service-token"
	if _, err := loadAgentTools("", get); err == nil {
		t.Fatal("invalid Milvus port was accepted")
	}
	values["MILVUS_PORT"] = ""
	tools, err := loadAgentTools("", get)
	if err != nil || tools.MilvusEndpoint != "http://127.0.0.1:19530" || tools.Embedding != nil {
		t.Fatalf("unexpected tool configuration: %v", err)
	}
	values["MILVUS_HOST"] = "::1"
	values["EMBEDDING_BASE_URL"] = "http://127.0.0.1:11434/v1"
	values["EMBEDDING_MODEL_NAME"] = "fixture"
	values["EMBEDDING_DIMENSION"] = "4"
	values["BRAVE_SEARCH_API_KEY"] = " fixture-web-key "
	tools, err = loadAgentTools("", get)
	if err != nil || tools.MilvusEndpoint != "http://[::1]:19530" || tools.Embedding == nil || tools.Embedding.Dimension != 4 ||
		tools.WebSearchKey != "fixture-web-key" {
		t.Fatalf("unexpected embedding tool configuration: %v", err)
	}
}
