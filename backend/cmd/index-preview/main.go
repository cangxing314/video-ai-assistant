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

type previewOptions struct {
	envFile, owner, version, milvusURL, buildID string
	record, publish                             bool
	embedding, hybrid                           bool
	revision                                    uint64
	query                                       *string
	limit                                       int
}

func main() {
	var options previewOptions
	flag.StringVar(&options.envFile, "env-file", "../.env", "path to a local KEY=VALUE file")
	flag.StringVar(&options.owner, "owner", "", "owner account UUID")
	flag.StringVar(&options.version, "version", "", "video version UUID")
	flag.StringVar(&options.milvusURL, "milvus-url", "", "Milvus HTTP endpoint")
	flag.StringVar(&options.buildID, "build-id", "", "existing build UUID")
	flag.BoolVar(&options.record, "record", false, "record the build in MySQL after verification")
	flag.BoolVar(&options.publish, "publish", false, "switch the publication to a verified build")
	flag.BoolVar(&options.embedding, "embedding", false, "build, publish or search model-backed transcript vectors")
	flag.BoolVar(&options.hybrid, "hybrid", false, "fuse transcript keyword and vector rankings when searching")
	flag.Uint64Var(&options.revision, "revision", 0, "current publication revision (0 for first publication)")
	flag.Func("query", "search text for the published index", func(query string) error {
		options.query = &query
		return nil
	})
	flag.IntVar(&options.limit, "limit", 10, "maximum number of search results (1–50)")
	flag.Parse()
	timeout := 10 * time.Second
	if options.embedding {
		timeout = 10 * time.Minute
	} else if options.milvusURL != "" {
		timeout = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	err := run(ctx, options)
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, options previewOptions) error {
	switch {
	case options.hybrid && options.query == nil:
		return errors.New("-hybrid requires -query")
	case options.embedding && options.milvusURL == "":
		return errors.New("-embedding requires -milvus-url")
	case options.embedding && (options.record || (options.buildID != "" && !options.publish)):
		return errors.New("-embedding records builds automatically; use -build-id with -publish")
	case options.query != nil && (options.buildID != "" || options.record || options.publish):
		return errors.New("-query uses the published build and cannot be combined with build operations")
	case options.query != nil && options.milvusURL == "":
		return errors.New("-query requires -milvus-url")
	case options.record && options.publish:
		return errors.New("use either -record or -publish")
	case (options.record || options.publish) && options.buildID == "":
		return errors.New("-record and -publish require -build-id")
	case options.buildID != "" && options.milvusURL == "":
		return errors.New("-build-id requires -milvus-url")
	case options.revision != 0 && !options.publish:
		return errors.New("-revision requires -publish")
	}
	ownerID, ownerErr := uuid.Parse(options.owner)
	versionID, versionErr := uuid.Parse(options.version)
	if ownerErr != nil || versionErr != nil {
		return errors.New("pass the owner and video version UUIDs with -owner and -version")
	}
	cfg, err := config.Load(options.envFile, true)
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
	if options.query != nil {
		search := indexing.TranscriptSearchOptions{MilvusEndpoint: options.milvusURL, Query: *options.query,
			Limit: options.limit, Hybrid: options.hybrid}
		if options.embedding {
			settings, err := config.LoadEmbedding(options.envFile)
			if err != nil {
				return err
			}
			search.Embedding = &settings
		}
		result, err := indexing.SearchPublishedTranscriptWithOptions(ctx, db, ownerID.String(), versionID.String(), search)
		if err != nil {
			return err
		}
		return encoder.Encode(result)
	}
	if options.embedding {
		if options.publish {
			buildID, err := uuid.Parse(options.buildID)
			if err != nil {
				return errors.New("Milvus build ID must be a UUID")
			}
			publication, err := indexing.PublishTranscriptEmbeddingBuild(ctx, db, options.milvusURL, ownerID.String(), versionID.String(), buildID.String(), options.revision)
			if err != nil {
				return err
			}
			return encoder.Encode(publication)
		}
		settings, err := config.LoadEmbedding(options.envFile)
		if err != nil {
			return err
		}
		build, err := indexing.BuildTranscriptEmbeddingIndex(ctx, db, options.milvusURL, ownerID.String(), versionID.String(), settings)
		if err != nil {
			return err
		}
		return encoder.Encode(build)
	}
	input, err := indexing.PrepareTranscript(ctx, db, ownerID.String(), versionID.String())
	if err != nil {
		return err
	}
	switch {
	case options.publish:
		publication, err := indexing.PublishTranscriptTestBuild(ctx, db, options.milvusURL, options.buildID, input, options.revision)
		if err != nil {
			return err
		}
		return encoder.Encode(publication)
	case options.record:
		verification, err := indexing.RecordTranscriptTestBuild(ctx, db, options.milvusURL, options.buildID, input)
		if err != nil {
			return err
		}
		return encoder.Encode(verification)
	case options.buildID != "":
		verification, err := indexing.VerifyTranscriptTestBuild(ctx, options.milvusURL, options.buildID, input)
		if err != nil {
			return err
		}
		return encoder.Encode(verification)
	case options.milvusURL != "":
		build, err := indexing.WriteTranscriptTestBuild(ctx, db, options.milvusURL, input)
		if err != nil {
			return err
		}
		return encoder.Encode(build)
	default:
		return encoder.Encode(input)
	}
}
