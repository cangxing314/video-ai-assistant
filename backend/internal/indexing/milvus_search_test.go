package indexing

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestVerifyTestBuildSearch(t *testing.T) {
	input := sampleTranscriptInput(3)
	input.Segments[0].Vector = [4]float32{0.5, -0.5, 0.25, -0.25}
	input.Segments[1].Vector = [4]float32{0.25, -0.25, 0.125, -0.125}
	input.Segments[2].Vector = [4]float32{-0.5, 0.5, -0.25, 0.25}
	buildID := uuid.NewString()
	for _, tc := range []struct {
		name, wantError string
		segment         int
		change          func(map[string]any)
	}{
		{name: "self hit"},
		{name: "tied closest vector", segment: 1, change: func(hit map[string]any) { hit["distance"] = 0.9999999 }},
		{name: "unrelated vector", segment: 2, wantError: "did not return an expected nearest segment"},
		{name: "wrong build", change: func(hit map[string]any) { hit["index_build_id"] = uuid.NewString() }, wantError: "unexpected scope"},
		{name: "wrong vector ID", change: func(hit map[string]any) { hit["vector_id"] = uuid.NewString() }, wantError: "did not return an expected nearest segment"},
		{name: "incorrect distance", change: func(hit map[string]any) { hit["distance"] = 0.5 }, wantError: "did not return an expected nearest segment"},
		{name: "empty result", segment: -1, wantError: "expected one search hit, got 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var data []map[string]any
			if tc.segment >= 0 {
				id := input.Segments[tc.segment].SegmentID
				hit := map[string]any{
					"vector_id": buildID + ":" + id, "segment_id": id, "owner_id": input.OwnerID, "version_id": input.VersionID,
					"index_build_id": buildID, "modality": input.Modality, "distance": 1,
				}
				if tc.change != nil {
					tc.change(hit)
				}
				data = append(data, hit)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Collection string            `json:"collectionName"`
					Vector     string            `json:"annsField"`
					Data       [][]float32       `json:"data"`
					Fields     []string          `json:"outputFields"`
					Filter     string            `json:"filter"`
					Level      string            `json:"consistencyLevel"`
					Params     map[string]string `json:"searchParams"`
					Limit      int               `json:"limit"`
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
					t.Error(err)
					http.Error(w, "bad request", http.StatusBadRequest)
					return
				}
				wantFilter := fmt.Sprintf(`index_build_id == "%s" and owner_id == "%s" and version_id == "%s" and modality == "transcript"`,
					buildID, input.OwnerID, input.VersionID)
				if r.Method != http.MethodPost || r.URL.Path != "/v2/vectordb/entities/search" || request.Collection != testCollection ||
					request.Vector != "vector" || request.Limit != 1 || request.Level != "Strong" || request.Params["metric_type"] != "COSINE" ||
					request.Filter != wantFilter || len(request.Data) != 1 || !slices.Equal(request.Data[0], input.Segments[0].Vector[:]) ||
					!slices.Equal(request.Fields, []string{"vector_id", "segment_id", "owner_id", "version_id", "index_build_id", "modality"}) {
					t.Errorf("unexpected search request: %s %s %+v", r.Method, r.URL, request)
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
			}))
			defer server.Close()
			client, err := newMilvusClient(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			hit, err := client.verifyTestBuildSearch(t.Context(), buildID, input)
			if tc.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantError) || hit != "" {
					t.Fatalf("expected %q, got hit %q, err %v", tc.wantError, hit, err)
				}
				return
			}
			if err != nil || hit != input.Segments[tc.segment].SegmentID {
				t.Fatalf("expected segment %s, got hit %q, err %v", input.Segments[tc.segment].SegmentID, hit, err)
			}
		})
	}
}
