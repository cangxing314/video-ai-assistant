package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"videoassistant/backend/internal/asr"
	"videoassistant/backend/internal/config"
)

func main() {
	envFile := flag.String("env-file", "../.env", "path to local ASR configuration")
	input := flag.String("input", "", "path to WAV from audio-preview")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	err := run(ctx, *envFile, *input)
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, envFile, input string) error {
	if input == "" {
		return errors.New("pass a WAV path with -input")
	}
	cfg, err := config.LoadASR(envFile)
	if err != nil {
		return err
	}
	client, err := asr.NewClient(cfg.BaseURL, cfg.APIKey, cfg.Model)
	if err != nil {
		return err
	}
	wav, err := os.Open(input)
	if err != nil {
		return err
	}
	defer wav.Close()
	transcript, err := client.Transcribe(ctx, wav)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(transcript)
}
