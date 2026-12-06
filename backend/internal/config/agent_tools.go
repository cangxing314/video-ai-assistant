package config

import (
	"errors"
	"net"
	"net/url"
	"strconv"
	"strings"

	"videoassistant/backend/internal/agentservice"
)

type AgentToolsConfig struct {
	Token             string
	MilvusEndpoint    string
	Embedding         *EmbeddingConfig
	AgentBaseURL      string
	WebSearchKey      string
	TranscriptHybrid  bool
	TranscriptContext bool
}

func LoadAgentTools(envFile string) (AgentToolsConfig, error) {
	get, err := environmentLookup(envFile)
	if err != nil {
		return AgentToolsConfig{}, err
	}
	return loadAgentTools(envFile, get)
}

func loadAgentTools(envFile string, get func(string) string) (AgentToolsConfig, error) {
	token := get("INTERNAL_SERVICE_TOKEN")
	if token == "" || token == "CHANGE_ME" {
		return AgentToolsConfig{}, nil
	}
	if !agentservice.ValidServiceToken(token) {
		return AgentToolsConfig{}, errors.New("invalid INTERNAL_SERVICE_TOKEN")
	}
	endpoint, err := milvusEndpoint(get)
	if err != nil {
		return AgentToolsConfig{}, err
	}
	agentPort := withDefault(get("AGENT_PORT"), "8000")
	if value, err := strconv.ParseUint(agentPort, 10, 16); err != nil || value == 0 {
		return AgentToolsConfig{}, errors.New("AGENT_PORT must be a TCP port")
	}
	cfg := AgentToolsConfig{Token: token, MilvusEndpoint: endpoint,
		AgentBaseURL: withDefault(get("AGENT_BASE_URL"), "http://127.0.0.1:"+agentPort),
		WebSearchKey: strings.TrimSpace(get("BRAVE_SEARCH_API_KEY"))}
	cfg.TranscriptHybrid, err = strconv.ParseBool(withDefault(get("TRANSCRIPT_HYBRID_SEARCH"), "false"))
	if err != nil {
		return AgentToolsConfig{}, errors.New("TRANSCRIPT_HYBRID_SEARCH must be a boolean")
	}
	cfg.TranscriptContext, err = strconv.ParseBool(withDefault(get("TRANSCRIPT_CONTEXT_EXPANSION"), "false"))
	if err != nil {
		return AgentToolsConfig{}, errors.New("TRANSCRIPT_CONTEXT_EXPANSION must be a boolean")
	}
	if strings.TrimSpace(get("EMBEDDING_BASE_URL")) != "" && strings.TrimSpace(get("EMBEDDING_MODEL_NAME")) != "" {
		settings, err := loadEmbedding(envFile, get)
		if err != nil {
			return AgentToolsConfig{}, err
		}
		cfg.Embedding = &settings
	}
	return cfg, nil
}

func LoadMilvusEndpoint(envFile string) (string, error) {
	get, err := environmentLookup(envFile)
	if err != nil {
		return "", err
	}
	return milvusEndpoint(get)
}

func milvusEndpoint(get func(string) string) (string, error) {
	port := withDefault(get("MILVUS_PORT"), "19530")
	if value, err := strconv.ParseUint(port, 10, 16); err != nil || value == 0 {
		return "", errors.New("MILVUS_PORT must be a TCP port")
	}
	host := withDefault(get("MILVUS_HOST"), "127.0.0.1")
	endpoint := url.URL{Scheme: "http", Host: net.JoinHostPort(host, port)}
	if parsed, err := url.Parse(endpoint.String()); err != nil || parsed.Hostname() != host || parsed.Port() != port || parsed.User != nil {
		return "", errors.New("MILVUS_HOST must be a host name or IP address")
	}
	return endpoint.String(), nil
}
