package config

import (
	"errors"
	"strconv"
	"strings"
)

type TextModelConfig struct {
	BaseURL            string
	APIKey             string
	Model              string
	GroundedJSONSchema bool
	GroundedNoThink    bool
}

var ErrTextModelNotConfigured = errors.New("text model is not configured: set TEXT_MODEL_BASE_URL and TEXT_MODEL_NAME")

func LoadTextModel(envFile string) (TextModelConfig, error) {
	get, err := environmentLookup(envFile)
	if err != nil {
		return TextModelConfig{}, err
	}
	cfg := TextModelConfig{
		BaseURL: strings.TrimSpace(get("TEXT_MODEL_BASE_URL")),
		Model:   strings.TrimSpace(get("TEXT_MODEL_NAME")),
	}
	if cfg == (TextModelConfig{}) && strings.TrimSpace(get("TEXT_MODEL_API_KEY")) == "" && strings.TrimSpace(get("TEXT_MODEL_KEY_FILE")) == "" {
		return TextModelConfig{}, ErrTextModelNotConfigured
	}
	if cfg.BaseURL == "" || cfg.Model == "" {
		return TextModelConfig{}, errors.New("set TEXT_MODEL_BASE_URL and TEXT_MODEL_NAME")
	}
	cfg.GroundedJSONSchema, err = strconv.ParseBool(withDefault(get("TEXT_MODEL_GROUNDED_JSON_SCHEMA"), "false"))
	if err != nil {
		return TextModelConfig{}, errors.New("TEXT_MODEL_GROUNDED_JSON_SCHEMA must be a boolean")
	}
	cfg.GroundedNoThink, err = strconv.ParseBool(withDefault(get("TEXT_MODEL_GROUNDED_NO_THINK"), "false"))
	if err != nil {
		return TextModelConfig{}, errors.New("TEXT_MODEL_GROUNDED_NO_THINK must be a boolean")
	}
	cfg.APIKey, err = loadModelKey(envFile, get, "TEXT_MODEL_API_KEY", "TEXT_MODEL_KEY_FILE")
	if err != nil {
		return TextModelConfig{}, err
	}
	return cfg, nil
}
