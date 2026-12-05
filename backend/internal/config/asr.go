package config

import (
	"errors"
	"strings"
)

type ASRConfig struct {
	BaseURL string
	APIKey  string
	Model   string
}

var ErrASRNotConfigured = errors.New("ASR is not configured: set ASR_MODEL_BASE_URL and ASR_MODEL_NAME")

func LoadASR(envFile string) (ASRConfig, error) {
	get, err := environmentLookup(envFile)
	if err != nil {
		return ASRConfig{}, err
	}
	cfg := ASRConfig{
		BaseURL: strings.TrimSpace(get("ASR_MODEL_BASE_URL")),
		Model:   strings.TrimSpace(get("ASR_MODEL_NAME")),
	}
	if cfg == (ASRConfig{}) && strings.TrimSpace(get("ASR_MODEL_API_KEY")) == "" && strings.TrimSpace(get("ASR_MODEL_KEY_FILE")) == "" {
		return ASRConfig{}, ErrASRNotConfigured
	}
	if cfg.BaseURL == "" || cfg.Model == "" {
		return ASRConfig{}, errors.New("set ASR_MODEL_BASE_URL and ASR_MODEL_NAME")
	}
	cfg.APIKey, err = loadModelKey(envFile, get, "ASR_MODEL_API_KEY", "ASR_MODEL_KEY_FILE")
	if err != nil {
		return ASRConfig{}, err
	}
	return cfg, nil
}
