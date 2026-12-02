package config

import (
	"fmt"
	"strconv"
)

type ModelQuotaConfig struct {
	Inflight, DailyTokens, UserDailyTokens, RunCalls int64
}

func LoadModelQuota(envFile string) (ModelQuotaConfig, error) {
	get, err := environmentLookup(envFile)
	if err != nil {
		return ModelQuotaConfig{}, err
	}
	var cfg ModelQuotaConfig
	for _, setting := range []struct {
		key, fallback string
		target        *int64
	}{
		{"MODEL_MAX_INFLIGHT", "4", &cfg.Inflight},
		{"MODEL_DAILY_TOKENS", "2000000", &cfg.DailyTokens},
		{"MODEL_USER_DAILY_TOKENS", "200000", &cfg.UserDailyTokens},
		{"MAX_MODEL_CALLS", "12", &cfg.RunCalls},
	} {
		value, err := strconv.ParseInt(withDefault(get(setting.key), setting.fallback), 10, 63)
		if err != nil || value < 1 {
			return ModelQuotaConfig{}, fmt.Errorf("%s must be a positive integer", setting.key)
		}
		*setting.target = value
	}
	return cfg, nil
}
