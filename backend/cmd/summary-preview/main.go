package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/google/uuid"

	"videoassistant/backend/internal/config"
	"videoassistant/backend/internal/summary"
)

type options struct {
	envFile, owner, version, expectedInputKey string
	inputOnly, save                           bool
}

func main() {
	var opts options
	flag.StringVar(&opts.envFile, "env-file", "../.env", "path to local database and text model configuration")
	flag.StringVar(&opts.owner, "owner", "", "owner account UUID")
	flag.StringVar(&opts.version, "version", "", "video version UUID")
	flag.BoolVar(&opts.inputOnly, "input-only", false, "describe the summary input without calling the model")
	flag.BoolVar(&opts.save, "save", false, "save the summary in MySQL or reuse the stored result")
	flag.StringVar(&opts.expectedInputKey, "expect-input-key", "", "require the current input key to match")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	err := run(ctx, opts)
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, opts options) error {
	if opts.inputOnly && (opts.save || opts.expectedInputKey != "") {
		return errors.New("use -input-only separately from -save and -expect-input-key")
	}
	ownerID, ownerErr := uuid.Parse(opts.owner)
	versionID, versionErr := uuid.Parse(opts.version)
	if ownerErr != nil || versionErr != nil {
		return errors.New("pass the owner and video version UUIDs with -owner and -version")
	}
	settings, err := config.LoadTextModel(opts.envFile)
	if err != nil {
		return err
	}
	client, err := summary.NewClient(settings.BaseURL, settings.APIKey, settings.Model)
	if err != nil {
		return err
	}
	cfg, err := config.Load(opts.envFile, true)
	if err != nil {
		return err
	}
	connector, err := mysql.NewConnector(cfg.MySQL)
	if err != nil {
		return err
	}
	db := sql.OpenDB(connector)
	defer db.Close()
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if opts.inputOnly {
		input, err := client.DescribeInput(ctx, db, ownerID.String(), versionID.String())
		if err != nil {
			return err
		}
		return encoder.Encode(input)
	}
	if opts.save {
		result, err := client.GenerateAndSaveForVersion(ctx, db, ownerID.String(), versionID.String(), opts.expectedInputKey)
		if err != nil {
			return err
		}
		return encoder.Encode(result)
	}

	result, err := client.GenerateForVersion(ctx, db, ownerID.String(), versionID.String(), opts.expectedInputKey)
	if err != nil {
		return err
	}
	return encoder.Encode(result)
}
