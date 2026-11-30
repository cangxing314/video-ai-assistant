package config

import (
	"errors"
	"strings"
)

type TextModelConfig struct {
	BaseURL string
	APIKey  string
	Model   string
}

func LoadTextModel(envFile string) (TextModelConfig, error) {
	get, err := environmentLookup(envFile)
	if err != nil {
		return TextModelConfig{}, err
	}
	cfg := TextModelConfig{
		BaseURL: strings.TrimSpace(get("TEXT_MODEL_BASE_URL")),
		APIKey:  strings.TrimSpace(get("TEXT_MODEL_API_KEY")),
		Model:   strings.TrimSpace(get("TEXT_MODEL_NAME")),
	}
	if cfg.BaseURL == "" || cfg.Model == "" {
		return TextModelConfig{}, errors.New("set TEXT_MODEL_BASE_URL and TEXT_MODEL_NAME")
	}
	return cfg, nil
}
