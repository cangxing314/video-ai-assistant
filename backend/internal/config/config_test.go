package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadUsesEnvironmentBeforeLocalFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("# development\nMYSQL_DATABASE=video\nMYSQL_USER=app\nMYSQL_PASSWORD='file-password'\nAPI_PORT=8082\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MYSQL_DATABASE", "test_video")
	t.Setenv("MYSQL_USER", "test_user")
	t.Setenv("MYSQL_PASSWORD", "environment-password")
	t.Setenv("MYSQL_PORT", "13306")
	t.Setenv("API_HOST", "")
	t.Setenv("API_PORT", "8083")
	t.Setenv("METRICS_PORT", "9092")
	t.Setenv("JWT_SECRET", strings.Repeat("f", 32))
	cfg, err := Load(path, false)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Address != "127.0.0.1:8083" || cfg.MetricsAddress != "127.0.0.1:9092" || cfg.MySQL.DBName != "test_video" ||
		cfg.MySQL.User != "test_user" || cfg.MySQL.Passwd != "environment-password" {
		t.Fatal("runtime environment did not override the file")
	}
	values, err := readValues(path)
	if err != nil || values["MYSQL_PASSWORD"] != "file-password" {
		t.Fatal("quoted values were not read correctly")
	}
}

func TestConfigRejectsInvalidPortAndShortSigningKey(t *testing.T) {
	values := map[string]string{
		"MYSQL_DATABASE": "video", "MYSQL_USER": "app", "MYSQL_PASSWORD": "fixture", "MYSQL_PORT": "bad",
	}
	get := func(key string) string { return values[key] }
	if _, err := loadConfig(get, false); err == nil || !strings.Contains(err.Error(), "MYSQL_PORT") {
		t.Fatalf("want a configuration error about MYSQL_PORT, got %v", err)
	}
	values["MYSQL_PORT"] = ""
	if _, err := loadConfig(get, false); err == nil || !strings.Contains(err.Error(), "JWT_SECRET") {
		t.Fatalf("want a configuration error about JWT_SECRET, got %v", err)
	}
	if _, err := loadConfig(get, true); err != nil {
		t.Fatalf("migration does not need the signing key: %v", err)
	}
}
