package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/go-sql-driver/mysql"
	"github.com/redis/go-redis/v9"
	gormmysql "gorm.io/driver/mysql"
	"gorm.io/gorm"
	gormlog "gorm.io/gorm/logger"

	"videoassistant/backend/internal/agentservice"
	"videoassistant/backend/internal/apiserver"
	"videoassistant/backend/internal/auth"
	"videoassistant/backend/internal/collections"
	"videoassistant/backend/internal/config"
	"videoassistant/backend/internal/conversations"
	"videoassistant/backend/internal/evaluation"
	"videoassistant/backend/internal/indexing"
	"videoassistant/backend/internal/ingest"
	"videoassistant/backend/internal/modelquota"
	"videoassistant/backend/internal/notes"
	"videoassistant/backend/internal/observability"
	"videoassistant/backend/internal/storage"
	"videoassistant/backend/internal/summary"
	"videoassistant/backend/internal/tasks"
	"videoassistant/backend/internal/vision"
	"videoassistant/backend/internal/weblookup"
	"videoassistant/backend/migrations"
)

func main() {
	envFile := flag.String("env-file", "../.env", "path to a local KEY=VALUE file")
	webDir := flag.String("web-dir", "../web", "path to the built video workspace")
	migrationOnly := flag.Bool("migrate-only", false, "apply schema migrations and exit")
	checkSchema := flag.Bool("check-schema", false, "verify schema compatibility and exit")
	flag.Parse()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)
	if *migrationOnly && *checkSchema {
		logger.Error("choose either -migrate-only or -check-schema")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, *envFile, *webDir, *migrationOnly, *checkSchema, logger); err != nil {
		logger.Error("api stopped", "error", err.Error())
		os.Exit(1)
	}
}

func run(ctx context.Context, envFile, webDir string, migrationOnly, checkSchema bool, logger *slog.Logger) error {
	cfg, err := config.Load(envFile, migrationOnly || checkSchema)
	if err != nil {
		return err
	}
	if migrationOnly {
		cfg.MySQL.MultiStatements = true
		cfg.MySQL.ReadTimeout = 0
	}
	connector, err := mysql.NewConnector(cfg.MySQL)
	if err != nil {
		return err
	}
	sqlDB := sql.OpenDB(connector)
	defer sqlDB.Close()
	sqlDB.SetMaxOpenConns(16)
	sqlDB.SetMaxIdleConns(4)
	sqlDB.SetConnMaxLifetime(5 * time.Minute)

	if migrationOnly {
		if err := migrations.Apply(ctx, sqlDB); err != nil {
			return fmt.Errorf("migrate database: %w", err)
		}
		logger.Info("database migrations applied")
		return nil
	}
	startup, cancel := context.WithTimeout(ctx, 5*time.Second)
	err = migrations.Check(startup, sqlDB)
	cancel()
	if err != nil {
		return fmt.Errorf("verify database schema (run with -migrate-only): %w", err)
	}
	if checkSchema {
		logger.Info("database schema verified")
		return nil
	}
	closeMetrics, err := observability.ServeMetrics(cfg.MetricsAddress, sqlDB, logger)
	if err != nil {
		return err
	}
	defer closeMetrics()
	db, err := gorm.Open(gormmysql.New(gormmysql.Config{Conn: sqlDB}), &gorm.Config{
		Logger: gormlog.Default.LogMode(gormlog.Silent),
	})
	if err != nil {
		return fmt.Errorf("open application database: %w", err)
	}
	loginLimiter := redis.NewClient(&redis.Options{
		Addr: cfg.RedisAddress, Password: cfg.RedisPassword, MaxRetries: -1, ContextTimeoutEnabled: true,
		DialTimeout: time.Second, ReadTimeout: time.Second, WriteTimeout: time.Second,
	})
	defer loginLimiter.Close()
	authService, err := auth.NewService(auth.NewRepository(db), cfg.SigningKey)
	if err != nil {
		return err
	}
	authService.WithLimiter(auth.NewRedisLimiter(loginLimiter))
	collectionService := collections.NewService(collections.NewRepository(db), cfg.SigningKey)
	fileStore, err := storage.NewLocal(cfg.StorageDir)
	if err != nil {
		return fmt.Errorf("open asset storage: %w", err)
	}
	planner, err := summary.ConfiguredClient(envFile)
	if err != nil {
		return err
	}
	visionClient, err := vision.ConfiguredClient(envFile)
	if err != nil {
		return err
	}
	agentTools, err := config.LoadAgentTools(envFile)
	if err != nil {
		return err
	}
	var agentClient *agentservice.Client
	if agentTools.Token != "" {
		agentClient, err = agentservice.NewClient(agentTools.AgentBaseURL, agentTools.Token)
		if err != nil {
			return err
		}
	}
	indexer, err := indexing.ConfiguredTranscriptIndexer(envFile)
	if err != nil {
		return err
	}
	uploadService := ingest.NewService(ingest.NewRepository(db).WithSummaryPlanner(planner).WithAutomaticIndex(indexer.Key()), fileStore, ingest.Config{
		PublicURL: cfg.PublicURL, ProbeBinary: cfg.ProbeBinary, SigningKey: cfg.SigningKey,
		FFmpegBinary:   cfg.FFmpegBinary,
		VisionClient:   visionClient,
		LinkDownloader: ingest.NewVideoLinkDownloader(cfg.VideoLinkDownloader, cfg.FFmpegBinary),
		MaxBytes:       cfg.MaxVideoBytes, MaxDurationMS: cfg.MaxVideoDurationMS,
	})
	gin.SetMode(gin.ReleaseMode)
	conversationRepo := conversations.NewRepository(db)
	var quota *modelquota.Ledger
	var limits config.ModelQuotaConfig
	if agentClient != nil || planner != nil {
		limits, err = config.LoadModelQuota(envFile)
		if err != nil {
			return err
		}
		quota = modelquota.New(sqlDB, limits)
	}
	evalProfile := evaluation.NewProfile(agentTools, planner, limits)
	if agentClient != nil {
		checkpoints := redis.NewClient(&redis.Options{
			Addr: cfg.RedisAddress, Password: cfg.RedisPassword, MaxRetries: -1, ContextTimeoutEnabled: true,
			DialTimeout: time.Second, ReadTimeout: time.Second, WriteTimeout: time.Second,
		})
		defer checkpoints.Close()
		execution := conversations.AgentExecution{Checkpoints: checkpoints, Model: planner,
			Quota: quota, RunModelCalls: limits.RunCalls, EvaluationProfile: evalProfile.ID, Logger: logger,
			TranscriptContext: agentTools.TranscriptContext}
		if search := weblookup.NewClient(agentTools.WebSearchKey); search != nil {
			execution.Web = search
		}
		conversationRepo.WithAgentExecution(execution)
	}
	handler := apiserver.New(authService, collectionService, uploadService, conversationRepo, notes.New(db, planner, quota),
		tasks.NewRepository(db), sqlDB.PingContext, logger, agentTools, evaluation.New(db, evalProfile, agentClient != nil))
	api := &http.Server{
		Addr: cfg.Address, Handler: apiserver.WithWorkspace(handler, os.DirFS(webDir)),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 5 * time.Minute,
		WriteTimeout: 5*time.Minute + 15*time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10,
	}
	listener, err := net.Listen("tcp", api.Addr)
	if err != nil {
		return fmt.Errorf("listen: %w", err)
	}
	stopped := make(chan error, 1)
	logger.Info("api listening", "address", listener.Addr().String())
	if agentClient != nil {
		workerContext, cancel := context.WithCancel(ctx)
		var workers sync.WaitGroup
		workers.Add(cfg.InteractiveConcurrency + cfg.EvaluationConcurrency)
		for range cfg.InteractiveConcurrency {
			go func() {
				defer workers.Done()
				conversationRepo.RunAgentWorker(workerContext, agentClient, func(err error) {
					logger.Error("Agent worker operation failed", "error_type", fmt.Sprintf("%T", err))
				})
			}()
		}
		for range cfg.EvaluationConcurrency {
			go func() {
				defer workers.Done()
				conversationRepo.RunEvaluationWorker(workerContext, agentClient, func(err error) {
					logger.Error("Evaluation worker operation failed", "error_type", fmt.Sprintf("%T", err))
				})
			}()
		}
		defer func() {
			cancel()
			workers.Wait()
		}()
	}
	go func() {
		stopped <- api.Serve(listener)
	}()
	select {
	case err := <-stopped:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return api.Shutdown(shutdown)
	}
}
