package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"videoassistant/backend/internal/ingest"
)

func main() {
	input := flag.String("input", "", "source MP4")
	output := flag.String("output", "", "path for a new WAV file")
	ffprobe := flag.String("ffprobe", "ffprobe", "ffprobe executable")
	ffmpeg := flag.String("ffmpeg", "ffmpeg", "FFmpeg executable")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	err := run(ctx, *input, *output, *ffprobe, *ffmpeg)
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, input, output, ffprobe, ffmpeg string) error {
	if input == "" || output == "" {
		return errors.New("pass the source MP4 with -input and the new WAV path with -output")
	}
	audio, err := ingest.ExtractTranscriptionAudio(ctx, ffprobe, ffmpeg, input, output)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(audio)
}
