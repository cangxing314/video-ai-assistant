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
	return loadEmbedding(get)
}

func LoadAutomaticIndex(envFile string) (*EmbeddingConfig, bool, error) {
	get, err := environmentLookup(envFile)
	if err != nil {
		return nil, false, err
	}
	if strings.TrimSpace(get("EMBEDDING_BASE_URL")) != "" || strings.TrimSpace(get("EMBEDDING_MODEL_NAME")) != "" {
		cfg, err := loadEmbedding(get)
		return &cfg, err == nil, err
	}
	synthetic, err := strconv.ParseBool(withDefault(get("QA_INDEX_SYNTHETIC"), "false"))
	if err != nil {
		return nil, false, errors.New("QA_INDEX_SYNTHETIC must be a boolean")
	}
	return nil, synthetic, nil
}

func loadEmbedding(get func(string) string) (EmbeddingConfig, error) {
	baseURL := strings.TrimSpace(get("EMBEDDING_BASE_URL"))
	model := strings.TrimSpace(get("EMBEDDING_MODEL_NAME"))
	if baseURL == "" || model == "" {
		return EmbeddingConfig{}, errors.New("set EMBEDDING_BASE_URL and EMBEDDING_MODEL_NAME")
	}
	dimension, err := strconv.Atoi(strings.TrimSpace(get("EMBEDDING_DIMENSION")))
	if err != nil || dimension <= 0 {
		return EmbeddingConfig{}, errors.New("EMBEDDING_DIMENSION must be a positive integer")
	}
	return EmbeddingConfig{BaseURL: baseURL, APIKey: strings.TrimSpace(get("EMBEDDING_API_KEY")), Model: model, Dimension: dimension}, nil
}
