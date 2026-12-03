package apiserver

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/hibiken/asynq"

	"videoassistant/backend/internal/auth"
	"videoassistant/backend/internal/config"
	"videoassistant/backend/internal/indexing"
	"videoassistant/backend/internal/ingest"
	"videoassistant/backend/internal/modelquota"
	"videoassistant/backend/internal/tasks"
)

func TestAutomaticTranscriptIndexBuildsMetersAndRetriesPublication(t *testing.T) {
	t.Run("embedding", func(t *testing.T) { testAutomaticTranscriptIndex(t, false) })
	t.Run("synthetic", func(t *testing.T) { testAutomaticTranscriptIndex(t, true) })
}

func testAutomaticTranscriptIndex(t *testing.T, synthetic bool) {
	t.Helper()
	db, files, fallback := ingestFixture(t)
	owner, token := registerAndLogin(t, fallback, map[string]string{"account": "auto-index", "password": "fixture password"})
	type vector struct {
		ID        string    `json:"vector_id"`
		Owner     string    `json:"owner_id"`
		Version   string    `json:"version_id"`
		Build     string    `json:"index_build_id"`
		Segment   string    `json:"segment_id"`
		Modality  string    `json:"modality"`
		Embedding []float32 `json:"vector"`
	}
	var mu sync.Mutex
	rows := map[string]vector{}
	var queriesFail atomic.Bool
	providerCalls := map[string]bool{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		var data any = map[string]any{}
		switch r.URL.Path {
		case "/v1/embeddings":
			id := r.Header.Get("X-Client-Request-Id")
			if uuid.Validate(id) != nil || providerCalls[id] {
				t.Errorf("expected a distinct usage reservation, got %q", id)
			}
			providerCalls[id] = true
			w.Header().Set("X-Request-Id", "model-"+id)
			_, _ = io.WriteString(w, `{"model":"fixture-auto","usage":{"total_tokens":11},"data":[{"index":0,"embedding":[1,0,0,0]}]}`)
			return
		case "/v2/vectordb/collections/create", "/v2/vectordb/collections/load":
		case "/v2/vectordb/collections/get_load_state":
			data = map[string]string{"loadState": "LoadStateLoaded"}
		case "/v2/vectordb/entities/insert":
			var input struct{ Data []vector }
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || len(input.Data) != 2 {
				t.Errorf("bad insert: %+v %v", input, err)
				http.Error(w, "invalid insert", 400)
				return
			}
			for _, entry := range input.Data {
				if entry.Owner != owner.ID || entry.ID != entry.Build+":"+entry.Segment || entry.Modality != "transcript" {
					t.Errorf("unscoped vector: %+v", entry)
				}
				rows[entry.ID] = entry
			}
			data = map[string]int{"insertCount": len(input.Data)}
		case "/v2/vectordb/entities/query":
			count := len(rows)
			if queriesFail.Swap(false) {
				count--
			}
			data = []map[string]int{{"count(*)": count}}
		case "/v2/vectordb/entities/get":
			var input struct {
				IDs []string `json:"id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				http.Error(w, "invalid get", 400)
				return
			}
			var verified []vector
			for _, id := range input.IDs {
				verified = append(verified, rows[id])
			}
			data = verified
		case "/v2/vectordb/entities/search":
			var input struct{ Data [][]float32 }
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || len(input.Data) != 1 {
				http.Error(w, "invalid verification search", 400)
				return
			}
			for _, row := range rows {
				if !slices.Equal(row.Embedding, input.Data[0]) {
					continue
				}
				data = []struct {
					vector
					Distance float64 `json:"distance"`
				}{{vector: row, Distance: 1}}
				break
			}
		default:
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
	}))
	defer server.Close()
	var settings *config.EmbeddingConfig
	wantModelCalls := 0
	if !synthetic {
		settings = &config.EmbeddingConfig{BaseURL: server.URL + "/v1", Model: "fixture-auto", Dimension: 4}
		wantModelCalls = 2
	}
	indexer, err := indexing.NewTranscriptIndexer(server.URL, settings)
	if err != nil {
		t.Fatal(err)
	}
	dbx := testGORM(t, db)
	ledger := modelquota.New(db, config.ModelQuotaConfig{Inflight: 2, InteractiveReserve: 1, DailyTokens: 10000, UserDailyTokens: 1000})
	repo := tasks.NewRepository(dbx).WithTranscriptIndexer(indexer).WithModelLedger(ledger)
	key := []byte("fixture-signing-key-for-collection-tests")
	authService, err := auth.NewService(auth.NewRepository(dbx), key)
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	ingestion := ingest.NewService(ingest.NewRepository(dbx).WithAutomaticIndex(indexer.Key()), files, ingest.Config{
		PublicURL: "http://127.0.0.1:8080", SigningKey: key, MaxBytes: 524288000, MaxDurationMS: 1800000,
	})
	handler := New(authService, nil, ingestion, nil, nil, repo, db.PingContext, logger, config.AgentToolsConfig{})
	worker := tasks.NewWorker(repo, files, logger, ingest.InspectSubtitle, nil)
	process := func(delivery tasks.Delivery) {
		t.Helper()
		message, err := json.Marshal(delivery)
		if err != nil {
			t.Fatal(err)
		}
		if err := worker.ProcessTask(t.Context(), asynq.NewTask(tasks.EventType, message)); err != nil {
			t.Fatal(err)
		}
	}
	source := srtA + "\n2\n00:00:02,500 --> 00:00:03,500\nSecond cue\n"
	video, requestID := confirmQueuedSubtitle(t, handler, token, subrip, source)
	path := "/api/v1/videos/" + video.ID
	version := video.Transcript.VersionID
	detail := func(status string) ingest.ProductState {
		t.Helper()
		response := request(handler, "GET", path, token, "", nil)
		wantStatus(t, response, 200)
		product := readResponse[ingest.Video](t, response).Products["qa_index"]
		if product.Status != status || product.TaskID == "" {
			t.Fatalf("wanted %s index task: %+v", status, product)
		}
		return product
	}
	process(loadDelivery(t, db, video.TaskIDs[0]))
	build := detail("queued")
	options := map[string][]string{"processing_options": {"qa_index"}}
	wantStatus(t, request(handler, "PUT", path+"/versions/"+version+"/processing-options", token, "", options), 200)
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM processing_tasks WHERE stage = ? AND request_id = ?", tasks.StageIndexBuild, requestID)
	process(loadDelivery(t, db, build.TaskID))
	pub := detail("queued")
	if pub.TaskID == build.TaskID {
		t.Fatal("verification did not enqueue a separate publishing stage")
	}
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM index_publications")
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM index_builds WHERE version_id = ? AND status = 'verified'", version)
	assertSQLCount(t, db, wantModelCalls, `SELECT COUNT(*) FROM model_call_reservations WHERE task_id = ? AND id <> task_attempt_id
		AND status = 'settled' AND actual_tokens = 11 AND provider_request_id LIKE 'model-%'`, build.TaskID)
	original := loadDelivery(t, db, pub.TaskID)
	queriesFail.Store(true)
	process(original)
	failed := detail("retry_wait")
	if failed.Reason != "INDEX_VERIFICATION_FAILED" {
		t.Fatalf("verification failure was lost: %+v", failed)
	}
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM index_publications")
	dbExec(t, db, "UPDATE processing_tasks SET next_retry_at = UTC_TIMESTAMP(6) WHERE id = ?", pub.TaskID)
	if err := repo.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	retry := loadDelivery(t, db, pub.TaskID)
	if retry == original {
		t.Fatal("retry did not advance delivery identity")
	}
	process(original)
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM index_publications")
	process(retry)
	process(retry)
	detail("available")
	assertSQLCount(t, db, 1, `SELECT COUNT(*) FROM index_publications p JOIN processing_tasks t ON t.index_build_id = p.build_id
		WHERE p.version_id = ? AND p.revision = 1 AND t.id = ? AND t.request_id = ?`, version, pub.TaskID, requestID)
	assertSQLCount(t, db, 2, "SELECT COUNT(*) FROM task_attempts WHERE task_id = ?", pub.TaskID)
	mu.Lock()
	defer mu.Unlock()
	if len(providerCalls) != wantModelCalls || len(rows) != 2 {
		t.Fatalf("publication retry rebuilt or re-embedded vectors: %d calls and %d rows", len(providerCalls), len(rows))
	}
	for _, row := range rows {
		if row.Version != version {
			t.Fatalf("unexpected vector binding: %+v", row)
		}
	}
}
