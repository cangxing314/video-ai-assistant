package apiserver

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/hibiken/asynq"
	"github.com/redis/go-redis/v9"

	"videoassistant/backend/internal/auth"
	"videoassistant/backend/internal/collections"
	"videoassistant/backend/internal/config"
	"videoassistant/backend/internal/conversations"
	"videoassistant/backend/internal/evaluation"
	"videoassistant/backend/internal/ingest"
	"videoassistant/backend/internal/modelquota"
	"videoassistant/backend/internal/summary"
	"videoassistant/backend/internal/tasks"
)

func TestEngineeringMixedLoad(t *testing.T) {
	dir, python, port := os.Getenv("ENGINEERING_REPORT_DIR"), os.Getenv("AGENT_TEST_PYTHON"), os.Getenv("TASK_TEST_REDIS_PORT")
	if dir == "" || python == "" || port == "" {
		t.Skip("mixed load requires ENGINEERING_REPORT_DIR, AGENT_TEST_PYTHON and TASK_TEST_REDIS_PORT")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	db, files, public := ingestFixture(t)
	owner, token := registerAndLogin(t, public, map[string]string{"account": "mixed-queries", "password": "fixture password"})
	importer, importToken := registerAndLogin(t, public, map[string]string{"account": "mixed-ingest", "password": "fixture password"})
	video := addVideo(t, db, owner.ID)
	source := seedConversationSource(t, db, files, video, 1, "产量是 10%。", 70)
	build := insertSearchableTestTranscriptBuild(t, db, owner.ID, source.version, source.cue)
	var activeModel, peakModel atomic.Int64
	const providerDelay = 120 * time.Millisecond
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/embeddings", "/v1/chat/completions":
			if uuid.Validate(r.Header.Get("X-Client-Request-Id")) != nil {
				t.Error("provider call did not carry a reservation ID")
			}
			active := activeModel.Add(1)
			defer activeModel.Add(-1)
			for peak := peakModel.Load(); active > peak && !peakModel.CompareAndSwap(peak, active); peak = peakModel.Load() {
			}
			time.Sleep(providerDelay)
			w.Header().Set("X-Request-Id", uuid.NewString())
			if r.URL.Path == "/v1/embeddings" {
				_, _ = io.WriteString(w, `{"model":"fixture-embedding","usage":{"total_tokens":12},"data":[{"index":0,"embedding":[1,0,0,0]}]}`)
				return
			}
			_, _ = io.WriteString(w, `{"model":"fixture-summary","usage":{"total_tokens":47},"choices":[{"finish_reason":"stop","message":{"content":"文字稿摘要"}}]}`)
		case "/v2/vectordb/collections/load":
			_, _ = io.WriteString(w, `{"code":0}`)
		case "/v2/vectordb/collections/get_load_state":
			_, _ = io.WriteString(w, `{"code":0,"data":{"loadState":"LoadStateLoaded"}}`)
		case "/v2/vectordb/entities/search":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": []any{map[string]any{
				"vector_id": build + ":" + source.cue, "segment_id": source.cue, "owner_id": owner.ID,
				"version_id": source.version, "index_build_id": build, "modality": "transcript", "distance": .9,
			}}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(remote.Close)
	embed := config.EmbeddingConfig{BaseURL: remote.URL + "/v1", Model: "fixture-embedding", Dimension: 4}
	indexConfig := fmt.Sprintf(`{"BaseURL":%q,"RequestedModel":%q,"Model":%q,"Metric":"COSINE","IndexType":"FLAT","InputFormat":"transcript-text-v1","Dimension":4}`,
		embed.BaseURL, embed.Model, embed.Model)
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(indexConfig)))
	dbExec(t, db, "UPDATE index_builds SET config = ?, config_sha256 = ?, collection_name = ? WHERE id = ?",
		indexConfig, hash, "transcript_embedding_"+hash, build)
	dbExec(t, db, "INSERT INTO index_publications (version_id, modality, build_id) VALUES (?, 'transcript', ?)", source.version, build)
	model, err := summary.NewClient(remote.URL+"/v1", "", "fixture-summary")
	if err != nil {
		t.Fatal(err)
	}
	const ingestWorkers, chatWorkers, evalWorkers = 2, 2, 1
	limits := config.ModelQuotaConfig{Inflight: 5, InteractiveReserve: 2, DailyTokens: 1000000, UserDailyTokens: 500000, RunCalls: 12}
	toolConfig := config.AgentToolsConfig{Token: "engineering-fixture-tools", MilvusEndpoint: remote.URL, Embedding: &embed}
	profile := evaluation.NewProfile(toolConfig, model, limits)
	ledger := modelquota.New(db, limits)
	dbx := testGORM(t, db)
	options := redisOptions("127.0.0.1:" + port)
	checkpoints := redis.NewClient(&redis.Options{Addr: options.Addr})
	t.Cleanup(func() { _ = checkpoints.Close() })
	agent := conversations.NewRepository(dbx).WithAgentExecution(conversations.AgentExecution{
		Quota: ledger, RunModelCalls: limits.RunCalls, EvaluationProfile: profile.ID, Checkpoints: checkpoints,
	})
	repo := tasks.NewRepository(dbx).WithSummaryPlanner(model).WithModelLedger(ledger)
	key := []byte("fixture-signing-key-for-collection-tests")
	authService, err := auth.NewService(auth.NewRepository(dbx), key)
	if err != nil {
		t.Fatal(err)
	}
	ingestion := ingest.NewService(ingest.NewRepository(dbx).WithSummaryPlanner(model), files, ingest.Config{
		PublicURL: "http://127.0.0.1:8080", SigningKey: key, MaxBytes: 524288000, MaxDurationMS: 1800000,
	})
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	handler := New(authService, collections.NewService(collections.NewRepository(dbx), key), ingestion, agent, nil,
		repo, db.PingContext, logger, toolConfig, evaluation.New(dbx, profile, true))
	client := launchEvaluationAgent(t, python, handler, toolConfig.Token)

	const ingestCount, chatCount, evalCount = 10, 8, 8
	collection := request(handler, "POST", collectionsURL, importToken, "mixed-collection", map[string]string{"title": "Mixed load"})
	wantStatus(t, collection, 201)
	batches := collectionsURL + "/" + readResponse[collections.Collection](t, collection).ID + "/import-batches"
	var selections []ingest.Selection
	for i := range ingestCount {
		content := []byte(fmt.Sprintf("1\n00:00:00,000 --> 00:00:02,000\nFixture %d\n", i))
		upload := declareUpload(t, handler, importToken, fmt.Sprint("mixed-upload-", i), subrip, content)
		wantStatus(t, putUpload(t, handler, upload, content), 204)
		selections = append(selections, ingest.Selection{UploadID: upload.ID, Title: fmt.Sprint("Fixture ", i),
			SourceKind: "subtitle", ProcessingOptions: []string{"summary"}})
	}
	created := request(handler, "POST", batches, importToken, "mixed-batch", map[string]any{"items": selections})
	wantStatus(t, created, 201)
	batch := readResponse[ingest.Batch](t, created)
	dataset := evaluation.DatasetInput{Name: "Mixed load", Assets: map[string]string{"text": video}}
	for i := range evalCount {
		dataset.Cases = append(dataset.Cases, evaluation.Case{Key: fmt.Sprint("case-", i), Category: "qa", Split: "development",
			Provenance: "synthetic_fixture", Input: evaluation.CaseInput{AssetRef: "text", Instruction: "视频说产量是多少？"},
			Expected: evaluation.Expected{Keywords: []string{"10%"}, Rubric: "引用原字幕"},
		})
	}
	imported := request(handler, "POST", "/api/v1/eval/datasets/import", token, "mixed-dataset", dataset)
	wantStatus(t, imported, 201)
	datasetID := readResponse[evaluation.DatasetVersion](t, imported).VersionID
	type submission struct {
		path, token, key string
		body             any
	}
	inputs := []submission{
		{"/api/v1/import-batches/" + batch.ID + "/confirm", importToken, "confirm-mixed", nil},
		{"/api/v1/eval/experiments", token, "eval-mixed", evaluation.ExperimentInput{DatasetVersionID: datasetID, AgentMode: "single"}},
	}
	for i := range chatCount {
		ref := fmt.Sprint("chat-mixed-", i)
		opened := request(handler, "POST", "/api/v1/videos/"+video+"/conversations", token, ref, map[string]string{"version_id": source.version})
		wantStatus(t, opened, 201)
		path := "/api/v1/conversations/" + readResponse[conversations.Conversation](t, opened).ID + "/messages"
		inputs = append(inputs, submission{path, token, ref, map[string]string{"content": "视频说产量是多少？"}})
	}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	broker := tasks.NewBroker(options)
	defer broker.Close()
	worker := asynq.NewServer(options, asynq.Config{
		Queues: map[string]int{tasks.QueueName: 1}, Concurrency: ingestWorkers, TaskCheckInterval: 50 * time.Millisecond,
		ShutdownTimeout: time.Second, LogLevel: asynq.ErrorLevel,
	})
	if err := worker.Start(tasks.NewWorker(repo, files, logger, ingest.InspectSubtitle, nil).WithSummaryClient(model)); err != nil {
		t.Fatal(err)
	}
	defer worker.Shutdown()
	var workers sync.WaitGroup
	onError := func(err error) { t.Errorf("agent worker: %v", err) }
	workers.Go(func() { tasks.RunMaintenance(ctx, repo, broker, logger) })
	for range chatWorkers {
		workers.Go(func() { agent.RunAgentWorker(ctx, client, onError) })
	}
	for range evalWorkers {
		workers.Go(func() { agent.RunEvaluationWorker(ctx, client, onError) })
	}
	defer func() { cancel(); workers.Wait() }()
	before := snapshotEngineeringRuntime()
	stopProfile := startEngineeringCPUProfile(t, dir)
	defer stopProfile()
	start := time.Now()
	type submissionResult struct {
		key   string
		reply *httptest.ResponseRecorder
	}
	replies := make(chan submissionResult, len(inputs))
	for _, input := range inputs {
		go func() {
			replies <- submissionResult{input.key, request(handler, "POST", input.path, input.token, input.key, input.body)}
		}()
	}
	requestIDs := make(map[string]bool)
	for range inputs {
		result := <-replies
		if result.reply.Code != 202 {
			t.Errorf("%s: status %d, want 202: %s", result.key, result.reply.Code, result.reply.Body)
		}
		requestIDs[result.reply.Header().Get("X-Request-ID")] = true
	}
	if t.Failed() {
		return
	}
	wantJobs := 2*ingestCount + chatCount + evalCount
	samples := waitForEngineeringJobs(t, ctx, db, importer.ID, wantJobs)
	duration := time.Since(start)
	stopProfile()
	for _, job := range samples {
		if !requestIDs[job.RequestID] || job.QueueMS < 0 || job.ExecutionMS < 0 || job.AttemptCount < 1 {
			t.Fatalf("job did not have a verifiable request and attempt: %+v", job)
		}
	}
	modelRows, err := db.Query(`SELECT TIMESTAMPDIFF(MICROSECOND, r.reserved_at, u.recorded_at) / 1000.0
		FROM model_call_reservations r JOIN usage_events u ON u.reservation_id = r.id AND u.status = 'settled'`)
	if err != nil {
		t.Fatal(err)
	}
	defer modelRows.Close()
	var metered []float64
	for modelRows.Next() {
		var elapsed float64
		if err := modelRows.Scan(&elapsed); err != nil {
			t.Fatal(err)
		}
		metered = append(metered, elapsed)
	}
	if err := modelRows.Err(); err != nil {
		t.Fatal(err)
	}
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM model_call_reservations WHERE status <> 'settled'")
	assertSQLCount(t, db, chatCount, `SELECT COUNT(*) FROM model_call_reservations m JOIN runs r ON r.id = m.run_id WHERE r.kind = 'chat' AND m.status = 'settled'`)
	if len(metered) != ingestCount+chatCount+evalCount {
		t.Errorf("settled %d model calls, expected %d", len(metered), ingestCount+chatCount+evalCount)
	}
	if peakModel.Load() < 2 || peakModel.Load() > limits.Inflight {
		t.Errorf("fixture model concurrency was %d, limit %d", peakModel.Load(), limits.Inflight)
	}
	cancel()
	workers.Wait()
	worker.Shutdown()
	runtime.GC()
	after := snapshotEngineeringRuntime()
	for _, name := range []string{"heap", "goroutine"} {
		file, err := os.Create(filepath.Join(dir, name+".pprof"))
		if err != nil {
			t.Fatal(err)
		}
		err = pprof.Lookup(name).WriteTo(file, 0)
		closeErr := file.Close()
		if err != nil || closeErr != nil {
			t.Fatalf("write %s profile: %v, %v", name, err, closeErr)
		}
	}
	groups := summarizeEngineeringJobs(t, samples, map[string]int{tasks.StagePrepare: ingestCount, tasks.StageSummary: ingestCount, "chat": chatCount, "evaluation": evalCount})
	var mysqlVersion string
	if err := db.QueryRow("SELECT VERSION()").Scan(&mysqlVersion); err != nil {
		t.Fatal(err)
	}
	redisInfo, err := checkpoints.Info(t.Context(), "server").Result()
	if err != nil {
		t.Fatal(err)
	}
	writeEngineeringEvidence(t, "mixed-load.json", map[string]any{
		"go": runtime.Version(), "os": runtime.GOOS, "architecture": runtime.GOARCH, "gomaxprocs": runtime.GOMAXPROCS(0),
		"mysql": mysqlVersion, "redis": engineeringRedisVersion(redisInfo), "duration_ms": duration.Milliseconds(),
		"workers":        map[string]int{"ingest": ingestWorkers, "chat": chatWorkers, "evaluation": evalWorkers},
		"model_inflight": limits.Inflight, "interactive_reserve": limits.InteractiveReserve,
		"provider_delay_ms": providerDelay.Milliseconds(), "provider_peak_inflight": peakModel.Load(),
		"model_reservation_to_settlement": summarizeTimings(metered), "before": before, "after": after,
		"groups": groups, "samples": samples,
	})
}

func engineeringRedisVersion(info string) string {
	for line := range strings.SplitSeq(info, "\r\n") {
		if version, found := strings.CutPrefix(line, "redis_version:"); found {
			return version
		}
	}
	return ""
}

type engineeringJob struct {
	ID           string    `json:"id"`
	RequestID    string    `json:"request_id"`
	Kind         string    `json:"kind"`
	Status       string    `json:"status"`
	Code         string    `json:"error_code,omitempty"`
	AttemptCount int       `json:"attempts"`
	StartedAt    time.Time `json:"started_at"`
	FinishedAt   time.Time `json:"finished_at"`
	QueueMS      float64   `json:"queue_ms"`
	ExecutionMS  float64   `json:"execution_ms"`
}

func waitForEngineeringJobs(t *testing.T, ctx context.Context, db *sql.DB, importer string, count int) []engineeringJob {
	t.Helper()
	ticker := time.NewTicker(40 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		rows, err := db.QueryContext(ctx, `SELECT t.id, t.request_id, t.stage, t.status, COALESCE(t.error_code, ''),
			t.attempt_count, a.started_at, a.finished_at, t.created_at
			FROM processing_tasks t JOIN task_attempts a ON a.task_id = t.id AND a.attempt_no = t.attempt_count
			WHERE t.owner_id = ? AND t.status IN ('succeeded','failed','cancelled') AND a.finished_at IS NOT NULL
			UNION ALL
			SELECT r.id, r.request_id, r.kind, r.status,
			COALESCE((SELECT e.payload->>'$.code' FROM run_events e WHERE e.run_id = r.id AND e.event_type = 'run.failed' ORDER BY e.seq DESC LIMIT 1), ''),
			r.execution_epoch, a.started_at, a.finished_at, r.created_at
			FROM runs r JOIN run_attempts a ON a.run_id = r.id AND a.execution_epoch = r.execution_epoch
			WHERE a.finished_at IS NOT NULL AND r.finished_at IS NOT NULL
			ORDER BY started_at, id`, importer)
		if err != nil {
			t.Fatal(err)
		}
		var jobs []engineeringJob
		for rows.Next() {
			var job engineeringJob
			var created time.Time
			if err := rows.Scan(&job.ID, &job.RequestID, &job.Kind, &job.Status, &job.Code, &job.AttemptCount,
				&job.StartedAt, &job.FinishedAt, &created); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			job.QueueMS = float64(job.StartedAt.Sub(created).Microseconds()) / 1000
			job.ExecutionMS = float64(job.FinishedAt.Sub(job.StartedAt).Microseconds()) / 1000
			jobs = append(jobs, job)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if len(jobs) >= count {
			return jobs
		}
		select {
		case <-ctx.Done():
			t.Fatalf("only %d of %d jobs reached a recorded terminal state", len(jobs), count)
		case <-ticker.C:
		}
	}
	t.Fatal(ctx.Err())
	return nil
}

func summarizeEngineeringJobs(t *testing.T, jobs []engineeringJob, expected map[string]int) map[string]any {
	t.Helper()
	result := make(map[string]any, len(expected))
	for kind, count := range expected {
		var queue, execution []float64
		states, errors := map[string]int{}, map[string]int{}
		var failed int
		for _, job := range jobs {
			if job.Kind != kind {
				continue
			}
			queue, execution = append(queue, job.QueueMS), append(execution, job.ExecutionMS)
			states[job.Status]++
			if job.Status != "succeeded" {
				failed++
				if job.Code != "" {
					errors[job.Code]++
				}
			}
		}
		if len(queue) != count {
			t.Fatalf("%s had %d jobs, expected %d", kind, len(queue), count)
		}
		if failed > 0 {
			t.Errorf("%s had %d non-successful jobs: states %v, errors %v", kind, failed, states, errors)
		}
		result[kind] = map[string]any{
			"queue": summarizeTimings(queue), "execution": summarizeTimings(execution),
			"states": states, "error_codes": errors, "non_success_rate": float64(failed) / float64(count),
		}
	}
	return result
}

func startEngineeringCPUProfile(t *testing.T, dir string) func() {
	t.Helper()
	file, err := os.Create(filepath.Join(dir, "cpu.pprof"))
	if err != nil {
		t.Fatal(err)
	}
	if err := pprof.StartCPUProfile(file); err != nil {
		file.Close()
		t.Fatal(err)
	}
	return sync.OnceFunc(func() {
		pprof.StopCPUProfile()
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	})
}

func snapshotEngineeringRuntime() map[string]uint64 {
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	return map[string]uint64{
		"heap_alloc_bytes": memory.HeapAlloc, "heap_objects": memory.HeapObjects, "goroutines": uint64(runtime.NumGoroutine()),
	}
}
