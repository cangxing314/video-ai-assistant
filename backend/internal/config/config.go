package config

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

type Config struct {
	Address                string
	MetricsAddress         string
	MySQL                  *mysql.Config
	SigningKey             []byte
	PublicURL              string
	StorageDir             string
	ProbeBinary            string
	FFmpegBinary           string
	VideoLinkDownloader    string
	MaxVideoBytes          int64
	MaxVideoDurationMS     int64
	RedisAddress           string
	RedisPassword          string
	IngestConcurrency      int
	InteractiveConcurrency int
	EvaluationConcurrency  int
}

func Load(envFile string, migrationOnly bool) (Config, error) {
	get, err := environmentLookup(envFile)
	if err != nil {
		return Config{}, err
	}
	return loadConfig(get, migrationOnly)
}

func environmentLookup(envFile string) (func(string) string, error) {
	values, err := readValues(envFile)
	if err != nil {
		return nil, fmt.Errorf("read environment file: %w", err)
	}
	return func(key string) string {
		if value, ok := os.LookupEnv(key); ok {
			return value
		}
		return values[key]
	}, nil
}

func loadConfig(get func(string) string, migrationOnly bool) (Config, error) {
	apiPort := withDefault(get("API_PORT"), "8080")
	metricsPort := get("METRICS_PORT")
	metricsAddress := ""
	if metricsPort != "" {
		if value, err := strconv.ParseUint(metricsPort, 10, 16); err != nil || value == 0 {
			return Config{}, errors.New("METRICS_PORT must be a TCP port")
		}
		metricsAddress = net.JoinHostPort("127.0.0.1", metricsPort)
	}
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
	publicURL := withDefault(get("PUBLIC_API_URL"), "http://127.0.0.1:"+apiPort)
	parsed, err := url.Parse(publicURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
		return Config{}, errors.New("PUBLIC_API_URL must be an HTTP origin")
	}
	maxBytes, err := strconv.ParseInt(withDefault(get("MAX_VIDEO_BYTES"), "524288000"), 10, 64)
	if err != nil || maxBytes < 1 || maxBytes > 524288000 {
		return Config{}, errors.New("MAX_VIDEO_BYTES must be between 1 and 524288000")
	}
	maxDuration, err := strconv.ParseInt(withDefault(get("MAX_VIDEO_DURATION_MS"), "1800000"), 10, 64)
	if err != nil || maxDuration < 1 {
		return Config{}, errors.New("MAX_VIDEO_DURATION_MS must be positive")
	}
	redisPort := withDefault(get("REDIS_PORT"), "6379")
	if value, err := strconv.ParseUint(redisPort, 10, 16); err != nil || value == 0 {
		return Config{}, errors.New("REDIS_PORT must be a TCP port")
	}
	ingestConcurrency, err := strconv.Atoi(withDefault(get("INGEST_CONCURRENCY"), "2"))
	if err != nil || ingestConcurrency < 1 || ingestConcurrency > 32 {
		return Config{}, errors.New("INGEST_CONCURRENCY must be between 1 and 32")
	}
	interactiveConcurrency, err := strconv.Atoi(withDefault(get("INTERACTIVE_CONCURRENCY"), "2"))
	if err != nil || interactiveConcurrency < 1 || interactiveConcurrency > 32 {
		return Config{}, errors.New("INTERACTIVE_CONCURRENCY must be between 1 and 32")
	}
	evaluationConcurrency, err := strconv.Atoi(withDefault(get("EVAL_CONCURRENCY"), "1"))
	if err != nil || evaluationConcurrency < 1 || evaluationConcurrency > 32 {
		return Config{}, errors.New("EVAL_CONCURRENCY must be between 1 and 32")
	}
	return Config{
		Address:                net.JoinHostPort(withDefault(get("API_HOST"), "127.0.0.1"), apiPort),
		MetricsAddress:         metricsAddress,
		MySQL:                  database,
		SigningKey:             signingKey,
		PublicURL:              publicURL,
		StorageDir:             withDefault(get("ASSET_STORAGE_DIR"), "../.local/assets"),
		ProbeBinary:            withDefault(get("FFPROBE_PATH"), "ffprobe"),
		FFmpegBinary:           withDefault(get("FFMPEG_PATH"), "ffmpeg"),
		VideoLinkDownloader:    withDefault(get("VIDEO_YTDLP_PATH"), get("BILIBILI_YTDLP_PATH")),
		MaxVideoBytes:          maxBytes,
		MaxVideoDurationMS:     maxDuration,
		RedisAddress:           net.JoinHostPort(withDefault(get("REDIS_HOST"), "127.0.0.1"), redisPort),
		RedisPassword:          get("REDIS_PASSWORD"),
		IngestConcurrency:      ingestConcurrency,
		InteractiveConcurrency: interactiveConcurrency,
		EvaluationConcurrency:  evaluationConcurrency,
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
