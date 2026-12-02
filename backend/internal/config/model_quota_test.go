package config

import (
	"path/filepath"
	"testing"
)

func TestModelQuotaInteractiveReserve(t *testing.T) {
	for _, tc := range []struct {
		name, inflight, reserve string
		want                    int64
		valid                   bool
	}{
		{"default", "4", "", 1, true},
		{"single slot", "1", "", 0, true},
		{"disabled", "4", "0", 0, true},
		{"custom", "4", "2", 2, true},
		{"consumes all slots", "4", "4", 0, false},
		{"negative", "4", "-1", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("MODEL_MAX_INFLIGHT", tc.inflight)
			t.Setenv("MODEL_INTERACTIVE_RESERVE", tc.reserve)
			for _, key := range []string{"MODEL_DAILY_TOKENS", "MODEL_USER_DAILY_TOKENS", "MAX_MODEL_CALLS"} {
				t.Setenv(key, "")
			}
			cfg, err := LoadModelQuota(filepath.Join(t.TempDir(), ".env"))
			if (err == nil) != tc.valid || cfg.InteractiveReserve != tc.want {
				t.Fatalf("unexpected reserve %d, err %v", cfg.InteractiveReserve, err)
			}
		})
	}
}
