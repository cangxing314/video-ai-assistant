package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"videoassistant/backend/internal/config"
	"videoassistant/backend/internal/embedding"
)

func main() {
	envFile := flag.String("env-file", "../.env", "path to local embedding configuration")
	flag.Parse()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	err := run(ctx, *envFile)
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, envFile string) error {
	cfg, err := config.LoadEmbedding(envFile)
	if err != nil {
		return err
	}
	client, err := embedding.NewClient(cfg.BaseURL, cfg.APIKey, cfg.Model, cfg.Dimension)
	if err != nil {
		return err
	}
	result, err := client.Embed(ctx, "A subtitle can be located by its start and end times.")
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(struct {
		Model     string `json:"model"`
		Dimension int    `json:"dimension"`
	}{Model: result.Model, Dimension: len(result.Vector)})
}
