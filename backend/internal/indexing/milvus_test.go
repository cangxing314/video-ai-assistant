package indexing

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
)

func TestWriteTranscriptTestBuild(t *testing.T) {
	var mu sync.Mutex
	var written [][]milvusVector
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL)
		}
		switch r.URL.Path {
		case "/v2/vectordb/collections/create":
			var request struct {
				Collection string `json:"collectionName"`
				Schema     struct {
					AutoID bool
					Fields []struct {
						FieldName, DataType string
						IsPrimary           bool
						ElementTypeParams   map[string]int
					}
				}
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Collection != testCollection ||
				request.Schema.AutoID || len(request.Schema.Fields) != 7 {
				t.Errorf("unexpected collection request: %+v, %v", request, err)
				http.Error(w, "bad schema", http.StatusBadRequest)
				return
			}
			primary, vector := request.Schema.Fields[0], request.Schema.Fields[1]
			if primary.FieldName != "vector_id" || !primary.IsPrimary || primary.DataType != "VarChar" ||
				vector.FieldName != "vector" || vector.DataType != "FloatVector" || vector.ElementTypeParams["dim"] != 4 {
				t.Errorf("unexpected primary or vector field: %+v, %+v", primary, vector)
			}
			fmt.Fprint(w, `{"code":0,"data":{}}`)
		case "/v2/vectordb/entities/insert":
			var request struct {
				Collection string `json:"collectionName"`
				Data       []milvusVector
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Collection != testCollection {
				t.Errorf("unexpected insert request: collection=%s, err=%v", request.Collection, err)
				http.Error(w, "bad rows", http.StatusBadRequest)
				return
			}
			mu.Lock()
			written = append(written, request.Data)
			mu.Unlock()
			fmt.Fprintf(w, `{"code":0,"data":{"insertCount":%d}}`, len(request.Data))
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	input := sampleTranscriptInput(testBatchSize + 1)
	first, err := writeFixtureTestBuild(t, server.URL, input)
	if err != nil || uuid.Validate(first.BuildID) != nil || first.Inserted != len(input.Segments) {
		t.Fatalf("first build: %+v, %v", first, err)
	}
	secondInput := input
	secondInput.Segments = input.Segments[:1]
	second, err := writeFixtureTestBuild(t, server.URL+"/", secondInput)
	if err != nil || uuid.Validate(second.BuildID) != nil || second.Inserted != 1 || second.BuildID == first.BuildID {
		t.Fatalf("second build: %+v, %v", second, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(written) != 3 || len(written[0]) != testBatchSize || len(written[1]) != 1 || len(written[2]) != 1 {
		t.Fatalf("expected two batches and a separate build, got %d batches", len(written))
	}
	for i, rows := range written {
		buildID, offset := first.BuildID, 0
		if i == 1 {
			offset = testBatchSize
		}
		if i == 2 {
			buildID = second.BuildID
		}
		for j, row := range rows {
			segment := input.Segments[offset+j]
			if row.VectorID != buildID+":"+segment.SegmentID || row.SegmentID != segment.SegmentID || row.BuildID != buildID ||
				row.OwnerID != input.OwnerID || row.VersionID != input.VersionID || row.Modality != input.Modality || !slices.Equal(row.Vector, segment.Vector[:]) {
				t.Fatalf("unexpected row: %+v", row)
			}
		}
	}
}

func TestWriteTranscriptTestBuildRejectsFailedBatch(t *testing.T) {
	for _, test := range []struct {
		name, body, want string
		status           int
	}{
		{"API error", `{"code":65535,"message":"insert rejected"}`, "insert rejected", 200},
		{"short insert", `{"code":0,"data":{"insertCount":0}}`, "reported 0 inserts", 200},
		{"HTTP error", `service unavailable`, "HTTP 503", 503},
	} {
		t.Run(test.name, func(t *testing.T) {
			var wroteFirstBatch atomic.Bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v2/vectordb/collections/create" {
					fmt.Fprint(w, `{"code":0}`)
					return
				}
				if !wroteFirstBatch.Swap(true) {
					fmt.Fprintf(w, `{"code":0,"data":{"insertCount":%d}}`, testBatchSize)
					return
				}
				w.WriteHeader(test.status)
				fmt.Fprint(w, test.body)
			}))
			defer server.Close()
			build, err := writeFixtureTestBuild(t, server.URL, sampleTranscriptInput(testBatchSize+1))
			if err == nil || !strings.Contains(err.Error(), test.want) || !strings.Contains(err.Error(), testCollection) || build != (TestBuild{}) {
				t.Fatalf("failed batch must return an error and no receipt, got %+v, %v", build, err)
			}
		})
	}
}

func sampleTranscriptInput(count int) TranscriptInput {
	input := TranscriptInput{
		OwnerID: uuid.NewString(), VersionID: uuid.NewString(), Modality: transcriptModality,
		Embedder: testEmbedder, Dimension: testDimension, Metric: testMetric,
	}
	for i := range count {
		input.Segments = append(input.Segments, SegmentVector{
			SegmentID: uuid.NewString(), Ordinal: uint32(i), Vector: syntheticVector(fmt.Sprint(i)),
		})
	}
	return input
}

func writeFixtureTestBuild(t *testing.T, endpoint string, input TranscriptInput) (TestBuild, error) {
	t.Helper()
	client, err := newMilvusClient(endpoint)
	if err != nil {
		return TestBuild{}, err
	}
	if err := input.validateTestVectors(); err != nil {
		return TestBuild{}, err
	}
	scope := transcriptBuildScope{buildID: uuid.NewString(), ownerID: input.OwnerID, versionID: input.VersionID}
	return client.writeTranscriptTestBuild(t.Context(), input, scope)
}
