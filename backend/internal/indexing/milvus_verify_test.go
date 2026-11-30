package indexing

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

func TestVerifyTranscriptTestBuild(t *testing.T) {
	for _, tc := range []struct {
		name, wantError string
		countDelta      int
		alterRows       func([]milvusVector) []milvusVector
	}{
		{name: "matching batches"},
		{name: "extra row", countDelta: 1, wantError: "Milvus has 202 rows, expected 201"},
		{name: "missing vector", alterRows: func(rows []milvusVector) []milvusVector { return rows[1:] }, wantError: "missing 1 expected vectors"},
		{name: "duplicate vector", alterRows: func(rows []milvusVector) []milvusVector { return append(rows, rows[0]) }, wantError: "unexpected or duplicate vector ID"},
		{name: "wrong owner", alterRows: func(rows []milvusVector) []milvusVector {
			rows[0].OwnerID = uuid.NewString()
			return rows
		}, wantError: "stored vector or metadata differs"},
		{name: "wrong vector dimension", alterRows: func(rows []milvusVector) []milvusVector {
			rows[0].Vector = append(slices.Clone(rows[0].Vector), 0.5)
			return rows
		}, wantError: "stored vector or metadata differs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := sampleTranscriptInput(testBatchSize + 1)
			buildID := uuid.NewString()
			stored := make(map[string]milvusVector, len(input.Segments))
			for _, segment := range input.Segments {
				id := buildID + ":" + segment.SegmentID
				stored[id] = milvusVector{
					VectorID: id, SegmentID: segment.SegmentID, OwnerID: input.OwnerID, VersionID: input.VersionID,
					BuildID: buildID, Modality: input.Modality, Vector: segment.Vector[:],
				}
			}
			var loadChecks, gets, searches atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Collection string   `json:"collectionName"`
					Filter     string   `json:"filter"`
					Fields     []string `json:"outputFields"`
					Level      string   `json:"consistencyLevel"`
					IDs        []string `json:"id"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Collection != testCollection {
					t.Errorf("unexpected %s request: %+v, %v", r.URL.Path, request, err)
					http.Error(w, "bad request", http.StatusBadRequest)
					return
				}
				switch r.URL.Path {
				case "/v2/vectordb/collections/load":
					fmt.Fprint(w, `{"code":0}`)
				case "/v2/vectordb/collections/get_load_state":
					state := "LoadStateLoaded"
					if loadChecks.Add(1) == 1 && tc.wantError == "" {
						state = "LoadStateLoading"
					}
					fmt.Fprintf(w, `{"code":0,"data":{"loadState":%q}}`, state)
				case "/v2/vectordb/entities/query":
					if request.Filter != fmt.Sprintf("index_build_id == %q", buildID) || request.Level != "Strong" ||
						!slices.Equal(request.Fields, []string{"count(*)"}) {
						t.Errorf("unexpected count request: %+v", request)
					}
					count := strconv.Itoa(len(stored) + tc.countDelta)
					fmt.Fprintf(w, `{"code":0,"data":[{"count(*)":%q}]}`, count)
				case "/v2/vectordb/entities/get":
					wantCount := testBatchSize
					if gets.Add(1) == 2 {
						wantCount = 1
					}
					if len(request.IDs) != wantCount || request.Level != "Strong" || !slices.Contains(request.Fields, "vector") {
						t.Errorf("unexpected get request: %d IDs, fields %v, consistency %q", len(request.IDs), request.Fields, request.Level)
					}
					rows := make([]milvusVector, 0, len(request.IDs))
					for _, id := range request.IDs {
						if row, ok := stored[id]; ok {
							rows = append(rows, row)
						} else {
							t.Errorf("get request contains an unrelated vector ID %s", id)
						}
					}
					slices.Reverse(rows)
					if tc.alterRows != nil && len(rows) > 0 {
						rows = tc.alterRows(rows)
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": rows})
				case "/v2/vectordb/entities/search":
					searches.Add(1)
					first := stored[buildID+":"+input.Segments[0].SegmentID]
					hit := struct {
						milvusVector
						Distance float64 `json:"distance"`
					}{first, 1}
					_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": []any{hit}})
				default:
					t.Errorf("unexpected endpoint %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()

			result, err := VerifyTranscriptTestBuild(t.Context(), server.URL, strings.ToUpper(buildID), input)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || result != (TestBuildVerification{}) {
					t.Fatalf("expected verification failure %q, got %+v, %v", tc.wantError, result, err)
				}
				if tc.countDelta != 0 && gets.Load() != 0 {
					t.Fatal("verification continued after the count mismatch")
				}
				if searches.Load() != 0 {
					t.Fatal("search ran after readback failed")
				}
				return
			}
			want := TestBuildVerification{
				Collection: testCollection, BuildID: buildID, Verified: len(stored), SearchHitSegmentID: input.Segments[0].SegmentID,
			}
			if err != nil || result != want || gets.Load() != 2 || loadChecks.Load() != 2 || searches.Load() != 1 {
				t.Fatalf("verification = %+v, %v, get calls %d, load checks %d, searches %d; want %+v", result, err, gets.Load(), loadChecks.Load(), searches.Load(), want)
			}
		})
	}
}
