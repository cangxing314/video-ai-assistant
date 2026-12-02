package indexing

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"

	"github.com/google/uuid"
)

const (
	testCollection = "transcript_synthetic_v1"
	testBatchSize  = 200
)

type TestBuild struct {
	Collection string `json:"collection"`
	BuildID    string `json:"build_id"`
	Inserted   int    `json:"inserted_count"`
}

type milvusVector struct {
	VectorID  string    `json:"vector_id"`
	SegmentID string    `json:"segment_id"`
	OwnerID   string    `json:"owner_id"`
	VersionID string    `json:"version_id"`
	BuildID   string    `json:"index_build_id"`
	Modality  string    `json:"modality"`
	Vector    []float32 `json:"vector"`
}

type milvusClient struct {
	base *url.URL
	http *http.Client
}

func newMilvusClient(endpoint string) (*milvusClient, error) {
	base, err := url.Parse(endpoint)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" ||
		base.User != nil || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" || (base.Path != "" && base.Path != "/") {
		return nil, errors.New("Milvus endpoint must be an HTTP origin")
	}
	return &milvusClient{base: base, http: &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (input TranscriptInput) validateTestVectors() error {
	if input.Modality != transcriptModality || input.Embedder != testEmbedder || input.Dimension != testDimension ||
		input.Metric != testMetric || len(input.Segments) == 0 {
		return errors.New("expected a nonempty transcript input with the configured test vectors")
	}
	return nil
}

func buildVectorID(buildID, segmentID string) string { return buildID + ":" + segmentID }

func (scope transcriptBuildScope) vectorRow(segmentID string, vector []float32) milvusVector {
	return milvusVector{
		VectorID: buildVectorID(scope.buildID, segmentID), SegmentID: segmentID,
		OwnerID: scope.ownerID, VersionID: scope.versionID, BuildID: scope.buildID,
		Modality: transcriptModality, Vector: vector,
	}
}

func WriteTranscriptTestBuild(ctx context.Context, db *sql.DB, endpoint string, input TranscriptInput) (TestBuild, error) {
	client, err := newMilvusClient(endpoint)
	if err != nil {
		return TestBuild{}, err
	}
	if err := input.validateTestVectors(); err != nil {
		return TestBuild{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, vectorWriteTimeout)
	defer cancel()
	scope := transcriptBuildScope{buildID: uuid.NewString(), ownerID: input.OwnerID, versionID: input.VersionID}
	if err := registerVectorWrite(ctx, db, client.base.String(), testCollection, scope); err != nil {
		return TestBuild{}, err
	}
	build, err := client.writeTranscriptTestBuild(ctx, input, scope)
	if err != nil {
		return TestBuild{}, err
	}
	if err := completeVectorWrite(ctx, db, scope.buildID); err != nil {
		return TestBuild{}, err
	}
	return build, nil
}

func (client *milvusClient) writeTranscriptTestBuild(ctx context.Context, input TranscriptInput, scope transcriptBuildScope) (TestBuild, error) {
	if err := client.post(ctx, "collections/create", transcriptCollectionSchema(testCollection, testDimension), nil); err != nil {
		return TestBuild{}, err
	}

	build := TestBuild{Collection: testCollection, BuildID: scope.buildID}
	for batch := range slices.Chunk(input.Segments, testBatchSize) {
		if err := client.insertBuildBatch(ctx, build.Collection, build.BuildID, scope.testVectorRows(batch)); err != nil {
			return TestBuild{}, err
		}
		build.Inserted += len(batch)
	}
	return build, nil
}

func (scope transcriptBuildScope) testVectorRows(segments []SegmentVector) []milvusVector {
	rows := make([]milvusVector, len(segments))
	for i := range segments {
		segment := &segments[i]
		rows[i] = scope.vectorRow(segment.SegmentID, segment.Vector[:])
	}
	return rows
}

func (client *milvusClient) insertBuildBatch(ctx context.Context, collection, buildID string, rows []milvusVector) error {
	var result struct {
		InsertCount int `json:"insertCount"`
	}
	err := client.post(ctx, "entities/insert", map[string]any{"collectionName": collection, "data": rows}, &result)
	if err != nil {
		return fmt.Errorf("build %s in %s: %w", buildID, collection, err)
	}
	if result.InsertCount != len(rows) {
		return fmt.Errorf("build %s in %s: Milvus reported %d inserts for a batch of %d", buildID, collection, result.InsertCount, len(rows))
	}
	return nil
}

func transcriptCollectionSchema(collection string, dimension int) map[string]any {
	fields := []map[string]any{
		{"fieldName": "vector_id", "dataType": "VarChar", "isPrimary": true, "elementTypeParams": map[string]int{"max_length": 73}},
		{"fieldName": "vector", "dataType": "FloatVector", "elementTypeParams": map[string]int{"dim": dimension}},
	}
	for _, name := range []string{"segment_id", "owner_id", "version_id", "index_build_id", "modality"} {
		fields = append(fields, map[string]any{"fieldName": name, "dataType": "VarChar", "elementTypeParams": map[string]int{"max_length": 36}})
	}
	return map[string]any{
		"collectionName": collection,
		"schema":         map[string]any{"autoID": false, "enableDynamicField": false, "fields": fields},
		"indexParams": []map[string]string{{
			"fieldName": "vector", "indexName": "vector_index", "metricType": testMetric, "indexType": testIndexType,
		}},
	}
}

func (client *milvusClient) post(ctx context.Context, route string, body, result any) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	endpoint := client.base.JoinPath("v2", "vectordb", route).String()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Milvus %s: HTTP %d", req.URL.Path, resp.StatusCode)
	}
	var reply struct {
		Code    *int            `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&reply); err != nil {
		return fmt.Errorf("decode Milvus %s reply: %w", req.URL.Path, err)
	}
	if reply.Code == nil {
		return fmt.Errorf("Milvus %s did not return a result code", req.URL.Path)
	}
	if *reply.Code != 0 {
		return fmt.Errorf("Milvus %s code %d: %s", req.URL.Path, *reply.Code, reply.Message)
	}
	if result != nil {
		if err := json.Unmarshal(reply.Data, result); err != nil {
			return fmt.Errorf("decode Milvus %s data: %w", req.URL.Path, err)
		}
	}
	return nil
}
