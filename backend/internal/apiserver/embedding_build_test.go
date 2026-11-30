package apiserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"videoassistant/backend/internal/config"
	"videoassistant/backend/internal/indexing"
)

func TestEmbeddingTranscriptBuildPublishAndSearch(t *testing.T) {
	db, _, handler := ingestFixture(t)
	owner, token := registerAndLogin(t, handler, map[string]string{"account": "embedding-owner", "password": "fixture password"})
	_, delivery := queuedSource(t, db, handler, token, srtA)
	var versionID string
	if err := db.QueryRow("SELECT version_id FROM processing_tasks WHERE id = ?", delivery.TaskID).Scan(&versionID); err != nil {
		t.Fatal(err)
	}
	segmentIDs := []string{uuid.NewString(), uuid.NewString()}
	texts := []string{"第一条字幕", "第二条字幕"}
	const searchText = "找第二段"
	for i, id := range segmentIDs {
		dbExec(t, db, `INSERT INTO segments (id, version_id, modality, ordinal, start_ms, end_ms, content)
			VALUES (?, ?, 'transcript', ?, ?, ?, ?)`, id, versionID, i, i*1000, (i+1)*1000, texts[i])
	}
	wantVectors := [][]float32{{0.1, 0.2, 0.3, 0.4, 0.5}, {0.6, 0.7, 0.8, 0.9, 1}}
	wantQuery := []float32{0.61, 0.71, 0.81, 0.91, 1}
	var mu sync.Mutex
	var requested []string
	type vectorRow struct {
		VectorID  string    `json:"vector_id"`
		SegmentID string    `json:"segment_id"`
		OwnerID   string    `json:"owner_id"`
		VersionID string    `json:"version_id"`
		BuildID   string    `json:"index_build_id"`
		Modality  string    `json:"modality"`
		Vector    []float32 `json:"vector"`
		Distance  float64   `json:"distance,omitempty"`
	}
	stored := make(map[string][]vectorRow)
	var milvusCalls int
	var failModel, changeModel bool
	var corruptBuildID string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Path == "/v1/embeddings" {
			var req struct{ Input, Model string }
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != "fixture-alias" {
				t.Errorf("embedding request = %+v, %v", req, err)
				http.Error(w, "bad request", http.StatusBadRequest)
				return
			}
			requested = append(requested, req.Input)
			i := slices.Index(texts, req.Input)
			var vector []float32
			switch {
			case req.Input == searchText:
				vector = wantQuery
			case i >= 0 && !(i == 1 && failModel):
				vector = wantVectors[i]
			default:
				http.Error(w, "embedding failed", http.StatusServiceUnavailable)
				return
			}
			model := "fixture-model"
			if changeModel {
				model = "changed-model"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"model": model, "data": []any{
				map[string]any{"index": 0, "embedding": vector},
			}})
			return
		}
		milvusCalls++
		var data any = map[string]any{}
		var req struct {
			CollectionName string
			Filter         string
			IDs            []string `json:"id"`
			Data           json.RawMessage
			Schema         struct {
				Fields []struct{ ElementTypeParams map[string]int }
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || !strings.HasPrefix(req.CollectionName, "transcript_embedding_") {
			t.Errorf("model collection request = %+v, %v", req, err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		filter := strings.TrimPrefix(req.Filter, `index_build_id == "`)
		buildID, _, _ := strings.Cut(filter, `"`)
		switch r.URL.Path {
		case "/v2/vectordb/collections/create":
			if len(req.Schema.Fields) < 2 || req.Schema.Fields[1].ElementTypeParams["dim"] != 5 {
				t.Errorf("collection schema = %+v", req.Schema)
			}
		case "/v2/vectordb/entities/insert":
			var written []vectorRow
			if err := json.Unmarshal(req.Data, &written); err != nil || len(written) != 2 {
				t.Errorf("inserted rows = %v, %v", written, err)
				http.Error(w, "bad rows", http.StatusBadRequest)
				return
			}
			stored[written[0].BuildID] = written
			data = map[string]int{"insertCount": len(written)}
		case "/v2/vectordb/collections/load":
		case "/v2/vectordb/collections/get_load_state":
			data = map[string]string{"loadState": "LoadStateLoaded"}
		case "/v2/vectordb/entities/query":
			data = []map[string]int{{"count(*)": len(stored[buildID])}}
		case "/v2/vectordb/entities/get":
			rows := make([]vectorRow, 0, len(req.IDs))
			for _, id := range req.IDs {
				buildID, _, _ := strings.Cut(id, ":")
				for _, row := range stored[buildID] {
					if row.VectorID == id {
						if buildID == corruptBuildID {
							row.Vector = slices.Clone(row.Vector)
							row.Vector[0] = 0
						}
						rows = append(rows, row)
					}
				}
			}
			data = rows
		case "/v2/vectordb/entities/search":
			wantFilter := fmt.Sprintf(`index_build_id == "%s" and owner_id == "%s" and version_id == "%s" and modality == "transcript"`, buildID, owner.ID, versionID)
			var vectors [][]float32
			rows := stored[buildID]
			if err := json.Unmarshal(req.Data, &vectors); err != nil || len(vectors) != 1 || len(rows) != 2 || req.Filter != wantFilter {
				t.Errorf("search request = %+v, %v", req, err)
				http.Error(w, "bad search", http.StatusBadRequest)
				return
			}
			switch {
			case slices.Equal(vectors[0], wantQuery):
				hit := rows[1]
				hit.Distance = 0.99
				data = []vectorRow{hit}
			case slices.Equal(vectors[0], wantVectors[0]):
				hit := rows[0]
				hit.Distance = 1
				data = []vectorRow{hit}
			default:
				t.Errorf("unexpected search vector %v", vectors[0])
				data = []vectorRow{}
			}
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
	}))
	defer server.Close()
	settings := config.EmbeddingConfig{BaseURL: server.URL + "/v1", Model: "fixture-alias", Dimension: 5}
	build := func(ownerID string) (indexing.TranscriptEmbeddingBuild, error) {
		return indexing.BuildTranscriptEmbeddingIndex(t.Context(), db, server.URL, ownerID, versionID, settings)
	}
	if _, err := build(uuid.NewString()); !errors.Is(err, indexing.ErrNoTranscript) {
		t.Fatalf("unowned transcript should fail before provider calls, got %v", err)
	}
	mu.Lock()
	failModel = true
	mu.Unlock()
	if _, err := build(owner.ID); err == nil || !strings.Contains(err.Error(), "HTTP 503") {
		t.Fatalf("model error should abort the build, got %v", err)
	}
	mu.Lock()
	calls := milvusCalls
	modelInputs := slices.Clone(requested)
	failModel, requested = false, nil
	mu.Unlock()
	if calls != 0 || !slices.Equal(modelInputs, texts) {
		t.Fatalf("expected first and second subtitle calls without Milvus writes, got %v and %d calls", modelInputs, calls)
	}

	receipt, err := build(owner.ID)
	if err != nil || !receipt.Recorded || receipt.Model != "fixture-model" || receipt.Dimension != 5 || receipt.Verified != 2 ||
		!strings.HasPrefix(receipt.Collection, "transcript_embedding_") {
		t.Fatalf("embedding build = %+v, %v", receipt, err)
	}
	mu.Lock()
	for i, row := range stored[receipt.BuildID] {
		if row.SegmentID != segmentIDs[i] || row.OwnerID != owner.ID || row.VersionID != versionID || row.Modality != "transcript" ||
			row.BuildID != receipt.BuildID || row.VectorID != receipt.BuildID+":"+segmentIDs[i] || !slices.Equal(row.Vector, wantVectors[i]) {
			t.Errorf("unexpected inserted vector %+v", row)
		}
	}
	mu.Unlock()
	assertSQLCount(t, db, 1, "SELECT COUNT(*) FROM index_builds WHERE status = 'verified' AND expected_count = 2")
	assertSQLCount(t, db, 0, "SELECT COUNT(*) FROM index_publications")
	publish := func(ownerID, buildID string, revision uint64) (indexing.TranscriptPublication, error) {
		return indexing.PublishTranscriptEmbeddingBuild(t.Context(), db, server.URL, ownerID, versionID, buildID, revision)
	}
	search := func(ownerID string, cfg config.EmbeddingConfig) (indexing.TranscriptSearchResult, error) {
		return indexing.SearchPublishedEmbeddingTranscript(t.Context(), db, server.URL, ownerID, versionID, searchText, 5, cfg)
	}
	if _, err := search(owner.ID, settings); !errors.Is(err, indexing.ErrNoPublishedTranscript) {
		t.Fatalf("search before publication = %v", err)
	}
	if _, err := publish(uuid.NewString(), receipt.BuildID, 0); !errors.Is(err, indexing.ErrVerifiedBuildRequired) {
		t.Fatalf("publish for another owner = %v", err)
	}
	if publication, err := publish(owner.ID, receipt.BuildID, 0); err != nil || publication.BuildID != receipt.BuildID || publication.Revision != 1 {
		t.Fatalf("initial publication = %+v, %v", publication, err)
	}
	assertPreviousHit := func() {
		t.Helper()
		result, err := search(owner.ID, settings)
		want := []indexing.TranscriptSearchHit{{SegmentID: segmentIDs[1], StartMS: 1000, EndMS: 2000, Content: texts[1], Score: 0.99}}
		if err != nil || result.BuildID != receipt.BuildID || result.Revision != 1 || !slices.Equal(result.Hits, want) {
			t.Fatalf("published query = %+v, %v; want %+v", result, err, want)
		}
	}
	assertPreviousHit()
	replacement, err := build(owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	corruptBuildID = replacement.BuildID
	mu.Unlock()
	if _, err := publish(owner.ID, replacement.BuildID, 1); err == nil || !strings.Contains(err.Error(), "stored vector or metadata differs") {
		t.Fatalf("corrupt replacement should fail, got %v", err)
	}
	assertPreviousHit()

	mu.Lock()
	modelCalls, milvusBefore := len(requested), milvusCalls
	changeModel = true
	mu.Unlock()
	wrongConfig := settings
	wrongConfig.Model = "different-alias"
	if _, err := search(owner.ID, wrongConfig); !errors.Is(err, indexing.ErrEmbeddingConfigMismatch) {
		t.Fatalf("search with different settings = %v", err)
	}
	if _, err := search(uuid.NewString(), settings); !errors.Is(err, indexing.ErrNoPublishedTranscript) {
		t.Fatalf("search for another owner = %v", err)
	}
	if _, err := search(owner.ID, settings); !errors.Is(err, indexing.ErrEmbeddingConfigMismatch) {
		t.Fatalf("search with changed provider model = %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requested) != modelCalls+1 || milvusCalls != milvusBefore {
		t.Fatalf("unexpected provider or Milvus calls for unauthorized or incompatible queries")
	}
}
