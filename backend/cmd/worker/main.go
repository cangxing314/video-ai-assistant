package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/hibiken/asynq"
	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
	gormlog "gorm.io/gorm/logger"

	"videoassistant/backend/internal/asr"
	"videoassistant/backend/internal/cleanup"
	"videoassistant/backend/internal/config"
	"videoassistant/backend/internal/frames"
	"videoassistant/backend/internal/indexing"
	"videoassistant/backend/internal/ingest"
	"videoassistant/backend/internal/modelquota"
	"videoassistant/backend/internal/observability"
	"videoassistant/backend/internal/storage"
	"videoassistant/backend/internal/summary"
	"videoassistant/backend/internal/tasks"
	"videoassistant/backend/internal/vision"
	"videoassistant/backend/migrations"
)

func main() {
	envFile := flag.String("env-file", "../.env", "path to a local KEY=VALUE file")
	role := flag.String("role", "all", "all, ingest, or dispatch")
	flag.Parse()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *envFile, *role, logger); err != nil {
		logger.Error("worker stopped", "error", err.Error())
		os.Exit(1)
	}
}

func run(ctx context.Context, envFile, role string, logger *slog.Logger) error {
	if role != "all" && role != "ingest" && role != "dispatch" {
		return fmt.Errorf("role must be all, ingest, or dispatch")
	}
	cfg, err := config.Load(envFile, true)
	if err != nil {
		return err
	}
	connector, err := mysql.NewConnector(cfg.MySQL)
	if err != nil {
		return err
	}
	sqlDB := sql.OpenDB(connector)
	defer sqlDB.Close()
	sqlDB.SetMaxOpenConns(cfg.IngestConcurrency + 4)
	sqlDB.SetMaxIdleConns(4)
	sqlDB.SetConnMaxLifetime(5 * time.Minute)
	startup, cancel := context.WithTimeout(ctx, 5*time.Second)
	err = migrations.Check(startup, sqlDB)
	cancel()
	if err != nil {
		return fmt.Errorf("verify database schema: %w", err)
	}
	closeMetrics, err := observability.ServeMetrics(cfg.MetricsAddress, nil, logger)
	if err != nil {
		return err
	}
	defer closeMetrics()
	db, err := gorm.Open(gormmysql.New(gormmysql.Config{Conn: sqlDB}), &gorm.Config{
		Logger: gormlog.Default.LogMode(gormlog.Silent),
	})
	if err != nil {
		return err
	}
	quota, err := config.LoadModelQuota(envFile)
	if err != nil {
		return err
	}
	repo := tasks.NewRepository(db).WithModelLedger(modelquota.New(sqlDB, quota))
	options := asynq.RedisClientOpt{
		Addr: cfg.RedisAddress, Password: cfg.RedisPassword, DialTimeout: 2 * time.Second,
		ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second,
	}
	files, err := storage.NewLocal(cfg.StorageDir)
	if err != nil {
		return err
	}
	if role != "dispatch" {
		var transcriber *asr.Client
		settings, err := config.LoadASR(envFile)
		if err == nil {
			transcriber, err = asr.NewClient(settings.BaseURL, settings.APIKey, settings.Model)
		}
		if err != nil && !errors.Is(err, config.ErrASRNotConfigured) {
			return err
		}
		summarizer, err := summary.ConfiguredClient(envFile)
		if err != nil {
			return err
		}
		visionClient, err := vision.ConfiguredClient(envFile)
		if err != nil {
			return err
		}
		indexer, err := indexing.ConfiguredTranscriptIndexer(envFile)
		if err != nil {
			return err
		}
		repo = repo.WithSummaryPlanner(summarizer).WithTranscriptIndexer(indexer)
		server := asynq.NewServer(options, asynq.Config{
			Concurrency: cfg.IngestConcurrency, Queues: map[string]int{tasks.QueueName: 1},
			ShutdownTimeout: 10 * time.Second,
		})
		mux := asynq.NewServeMux()
		worker := tasks.NewWorker(repo, files, logger, ingest.InspectSubtitle,
			ingest.NewMP4Inspector(cfg.ProbeBinary, cfg.FFmpegBinary, transcriber)).
			WithSummaryClient(summarizer).WithFrameExtractor(frames.NewExtractor(cfg.FFmpegBinary)).WithVisionClient(visionClient)
		mux.Handle(tasks.EventType, worker)
		if err := server.Start(mux); err != nil {
			return err
		}
		defer server.Shutdown()
	}
	logger.Info("worker started", "role", role)
	if role == "ingest" {
		<-ctx.Done()
		return nil
	}
	milvus, err := config.LoadMilvusEndpoint(envFile)
	if err != nil {
		return err
	}
	cleanupContext, stopCleanup := context.WithCancel(ctx)
	cleanupDone := make(chan struct{})
	go func() {
		defer close(cleanupDone)
		cleanup.NewVideoWorker(db, files, milvus, logger).Run(cleanupContext)
	}()
	defer func() {
		stopCleanup()
		<-cleanupDone
	}()
	broker := tasks.NewBroker(options)
	defer broker.Close()
	tasks.RunMaintenance(ctx, repo, broker, logger)
	return nil
}
