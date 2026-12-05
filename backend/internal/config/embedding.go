package config

import (
	"errors"
	"strconv"
	"strings"
)

type EmbeddingConfig struct {
	BaseURL   string
	APIKey    string
	Model     string
	Dimension int
}

func LoadEmbedding(envFile string) (EmbeddingConfig, error) {
	get, err := environmentLookup(envFile)
	if err != nil {
		return EmbeddingConfig{}, err
	}
	return loadEmbedding(envFile, get)
}

func LoadAutomaticIndex(envFile string) (*EmbeddingConfig, bool, error) {
	get, err := environmentLookup(envFile)
	if err != nil {
		return nil, false, err
	}
	if embeddingConfigured(get) {
		cfg, err := loadEmbedding(envFile, get)
		return &cfg, err == nil, err
	}
	synthetic, err := strconv.ParseBool(withDefault(get("QA_INDEX_SYNTHETIC"), "false"))
	if err != nil {
		return nil, false, errors.New("QA_INDEX_SYNTHETIC must be a boolean")
	}
	return nil, synthetic, nil
}

func embeddingConfigured(get func(string) string) bool {
	return strings.TrimSpace(get("EMBEDDING_BASE_URL")) != "" || strings.TrimSpace(get("EMBEDDING_MODEL_NAME")) != "" ||
		strings.TrimSpace(get("EMBEDDING_KEY_FILE")) != ""
}

func loadEmbedding(envFile string, get func(string) string) (EmbeddingConfig, error) {
	baseURL := strings.TrimSpace(get("EMBEDDING_BASE_URL"))
	model := strings.TrimSpace(get("EMBEDDING_MODEL_NAME"))
	if baseURL == "" || model == "" {
		return EmbeddingConfig{}, errors.New("set EMBEDDING_BASE_URL and EMBEDDING_MODEL_NAME")
	}
	dimension, err := strconv.Atoi(strings.TrimSpace(get("EMBEDDING_DIMENSION")))
	if err != nil || dimension <= 0 {
		return EmbeddingConfig{}, errors.New("EMBEDDING_DIMENSION must be a positive integer")
	}
	key, err := loadModelKey(envFile, get, "EMBEDDING_API_KEY", "EMBEDDING_KEY_FILE")
	if err != nil {
		return EmbeddingConfig{}, err
	}
	return EmbeddingConfig{BaseURL: baseURL, APIKey: key, Model: model, Dimension: dimension}, nil
}
