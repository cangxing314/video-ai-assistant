package config

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

type Config struct {
	Address    string
	MySQL      *mysql.Config
	SigningKey []byte
}

func Load(envFile string, migrationOnly bool) (Config, error) {
	values, err := readValues(envFile)
	if err != nil {
		return Config{}, fmt.Errorf("read environment file: %w", err)
	}
	return loadConfig(func(key string) string {
		if value, ok := os.LookupEnv(key); ok {
			return value
		}
		return values[key]
	}, migrationOnly)
}

func loadConfig(get func(string) string, migrationOnly bool) (Config, error) {
	apiPort := withDefault(get("API_PORT"), "8080")
	mysqlPort := withDefault(get("MYSQL_PORT"), "13306")
	for _, setting := range []struct{ name, port string }{{"API_PORT", apiPort}, {"MYSQL_PORT", mysqlPort}} {
		if value, err := strconv.ParseUint(setting.port, 10, 16); err != nil || value == 0 {
			return Config{}, fmt.Errorf("%s must be a TCP port", setting.name)
		}
	}

	database := mysql.NewConfig()
	database.User = get("MYSQL_USER")
	database.Passwd = get("MYSQL_PASSWORD")
	database.DBName = get("MYSQL_DATABASE")
	database.Net = "tcp"
	database.Addr = net.JoinHostPort(withDefault(get("MYSQL_HOST"), "127.0.0.1"), mysqlPort)
	database.ParseTime = true
	database.Loc = time.UTC
	database.Timeout = 3 * time.Second
	database.ReadTimeout = 5 * time.Second
	database.WriteTimeout = 5 * time.Second
	database.Params = map[string]string{"time_zone": "'+00:00'", "charset": "utf8mb4"}
	if database.User == "" || database.DBName == "" || database.Passwd == "CHANGE_ME" {
		return Config{}, errors.New("set MYSQL_USER, MYSQL_DATABASE and a valid MYSQL_PASSWORD")
	}

	signingKey := []byte(get("JWT_SECRET"))
	if !migrationOnly && len(signingKey) < 32 {
		return Config{}, errors.New("JWT_SECRET must contain at least 32 bytes")
	}
	return Config{
		Address:    net.JoinHostPort(withDefault(get("API_HOST"), "127.0.0.1"), apiPort),
		MySQL:      database,
		SigningKey: signingKey,
	}, nil
}

func readValues(path string) (map[string]string, error) {
	values := make(map[string]string)
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return values, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	for number := 1; scanner.Scan(); number++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key, value = strings.TrimSpace(key), strings.TrimSpace(value)
		if !ok || key == "" {
			return nil, fmt.Errorf("line %d must use KEY=VALUE", number)
		}
		if len(value) >= 2 && (value[0] == '\'' || value[0] == '"') && value[0] == value[len(value)-1] {
			value = value[1 : len(value)-1]
		}
		values[key] = value
	}
	return values, scanner.Err()
}

func withDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
