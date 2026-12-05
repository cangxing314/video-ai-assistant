package config

import (
	"errors"
	"path/filepath"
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
		APIKey:  strings.TrimSpace(get("ASR_MODEL_API_KEY")),
		Model:   strings.TrimSpace(get("ASR_MODEL_NAME")),
	}
	keyFile := strings.TrimSpace(get("ASR_MODEL_KEY_FILE"))
	if cfg == (ASRConfig{}) && keyFile == "" {
		return ASRConfig{}, ErrASRNotConfigured
	}
	if cfg.BaseURL == "" || cfg.Model == "" {
		return ASRConfig{}, errors.New("set ASR_MODEL_BASE_URL and ASR_MODEL_NAME")
	}
	if keyFile != "" {
		if cfg.APIKey != "" {
			return ASRConfig{}, errors.New("configure only one ASR key source")
		}
		if !filepath.IsAbs(keyFile) {
			keyFile = filepath.Join(filepath.Dir(envFile), keyFile)
		}
		cfg.APIKey, err = readProtectedASRKey(keyFile)
		if err != nil {
			return ASRConfig{}, err
		}
	}
	return cfg, nil
}
