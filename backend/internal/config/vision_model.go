package config

import (
	"errors"
	"strings"
)

type VisionModelConfig struct{ BaseURL, APIKey, Model string }

var ErrVisionModelNotConfigured = errors.New("vision model is not configured")

func LoadVisionModel(envFile string) (VisionModelConfig, error) {
	get, err := environmentLookup(envFile)
	if err != nil {
		return VisionModelConfig{}, err
	}
	cfg := VisionModelConfig{
		BaseURL: strings.TrimSpace(get("VISION_MODEL_BASE_URL")),
		APIKey:  strings.TrimSpace(get("VISION_MODEL_API_KEY")),
		Model:   strings.TrimSpace(get("VISION_MODEL_NAME")),
	}
	if cfg == (VisionModelConfig{}) {
		return VisionModelConfig{}, ErrVisionModelNotConfigured
	}
	if cfg.BaseURL == "" || cfg.Model == "" {
		return VisionModelConfig{}, errors.New("set VISION_MODEL_BASE_URL and VISION_MODEL_NAME")
	}
	return cfg, nil
}
