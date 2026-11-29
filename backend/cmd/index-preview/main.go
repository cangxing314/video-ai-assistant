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
	"videoassistant/backend/internal/indexing"
)

func main() {
	envFile := flag.String("env-file", "../.env", "path to a local KEY=VALUE file")
	owner := flag.String("owner", "", "owner account UUID")
	version := flag.String("version", "", "video version UUID")
	milvusURL := flag.String("milvus-url", "", "Milvus HTTP endpoint for writing or verifying test vectors")
	buildID := flag.String("build-id", "", "verify an existing test build by its UUID")
	flag.Parse()
	timeout := 10 * time.Second
	if *milvusURL != "" {
		timeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	err := run(ctx, *envFile, *owner, *version, *milvusURL, *buildID)
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, envFile, owner, version, milvusURL, buildID string) error {
	if buildID != "" && milvusURL == "" {
		return errors.New("-build-id requires -milvus-url")
	}
	ownerID, ownerErr := uuid.Parse(owner)
	versionID, versionErr := uuid.Parse(version)
	if ownerErr != nil || versionErr != nil {
		return errors.New("pass the owner and video version UUIDs with -owner and -version")
	}
	cfg, err := config.Load(envFile, true)
	if err != nil {
		return err
	}
	connector, err := mysql.NewConnector(cfg.MySQL)
	if err != nil {
		return err
	}
	db := sql.OpenDB(connector)
	defer db.Close()
	input, err := indexing.PrepareTranscript(ctx, db, ownerID.String(), versionID.String())
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if buildID != "" {
		verification, err := indexing.VerifyTranscriptTestBuild(ctx, milvusURL, buildID, input)
		if err != nil {
			return err
		}
		return encoder.Encode(verification)
	}
	if milvusURL != "" {
		build, err := indexing.WriteTranscriptTestBuild(ctx, milvusURL, input)
		if err != nil {
			return err
		}
		return encoder.Encode(build)
	}
	return encoder.Encode(input)
}
