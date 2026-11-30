package indexing

import (
	"bytes"
	"context"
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

func WriteTranscriptTestBuild(ctx context.Context, endpoint string, input TranscriptInput) (TestBuild, error) {
	client, err := newMilvusClient(endpoint)
	if err != nil {
		return TestBuild{}, err
	}
	if err := input.validateTestVectors(); err != nil {
		return TestBuild{}, err
	}
	if err := client.post(ctx, "collections/create", testCollectionSchema(), nil); err != nil {
		return TestBuild{}, err
	}

	build := TestBuild{Collection: testCollection, BuildID: uuid.NewString()}
	for batch := range slices.Chunk(input.Segments, testBatchSize) {
		rows := make([]milvusVector, len(batch))
		for i := range batch {
			segment := &batch[i]
			// 同一个片段可被多次构建。主键加上本次构建 ID，每次写入都能分开查。
			rows[i] = milvusVector{
				VectorID: buildVectorID(build.BuildID, segment.SegmentID), SegmentID: segment.SegmentID,
				OwnerID: input.OwnerID, VersionID: input.VersionID, BuildID: build.BuildID,
				Modality: input.Modality, Vector: segment.Vector[:],
			}
		}
		var result struct {
			InsertCount int `json:"insertCount"`
		}
		err := client.post(ctx, "entities/insert", map[string]any{
			"collectionName": build.Collection, "data": rows,
		}, &result)
		if err != nil {
			return TestBuild{}, fmt.Errorf("build %s in %s: %w", build.BuildID, build.Collection, err)
		}
		if result.InsertCount != len(rows) {
			return TestBuild{}, fmt.Errorf("build %s in %s: Milvus reported %d inserts for a batch of %d", build.BuildID, build.Collection, result.InsertCount, len(rows))
		}
		build.Inserted += result.InsertCount
	}
	return build, nil
}

func testCollectionSchema() map[string]any {
	fields := []map[string]any{
		{"fieldName": "vector_id", "dataType": "VarChar", "isPrimary": true, "elementTypeParams": map[string]int{"max_length": 73}},
		{"fieldName": "vector", "dataType": "FloatVector", "elementTypeParams": map[string]int{"dim": testDimension}},
	}
	for _, name := range []string{"segment_id", "owner_id", "version_id", "index_build_id", "modality"} {
		fields = append(fields, map[string]any{"fieldName": name, "dataType": "VarChar", "elementTypeParams": map[string]int{"max_length": 36}})
	}
	return map[string]any{
		"collectionName": testCollection,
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
