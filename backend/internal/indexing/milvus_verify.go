package indexing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
)

type TestBuildVerification struct {
	Collection         string `json:"collection"`
	BuildID            string `json:"build_id"`
	Verified           int    `json:"verified_count"`
	SearchHitSegmentID string `json:"search_hit_segment_id"`
	Recorded           bool   `json:"recorded,omitempty"`
}

func VerifyTranscriptTestBuild(ctx context.Context, endpoint, buildID string, input TranscriptInput) (TestBuildVerification, error) {
	id, err := uuid.Parse(buildID)
	if err != nil {
		return TestBuildVerification{}, errors.New("Milvus build ID must be a UUID")
	}
	if err := input.validateTestVectors(); err != nil {
		return TestBuildVerification{}, err
	}
	client, err := newMilvusClient(endpoint)
	if err != nil {
		return TestBuildVerification{}, err
	}
	if err := client.loadCollection(ctx, testCollection); err != nil {
		return TestBuildVerification{}, err
	}
	buildID = id.String()
	if err := client.verifyBuildCount(ctx, testCollection, buildID, len(input.Segments)); err != nil {
		return TestBuildVerification{}, err
	}
	scope := transcriptBuildScope{buildID: buildID, ownerID: input.OwnerID, versionID: input.VersionID}
	for batch := range slices.Chunk(input.Segments, testBatchSize) {
		if err := client.verifyBuildBatch(ctx, testCollection, buildID, scope.testVectorRows(batch)); err != nil {
			return TestBuildVerification{}, err
		}
	}
	hit, err := client.verifyTestBuildSearch(ctx, buildID, input)
	if err != nil {
		return TestBuildVerification{}, err
	}
	return TestBuildVerification{
		Collection: testCollection, BuildID: buildID, Verified: len(input.Segments), SearchHitSegmentID: hit,
	}, nil
}

func (client *milvusClient) loadCollection(ctx context.Context, collection string) error {
	request := map[string]string{"collectionName": collection}
	if err := client.post(ctx, "collections/load", request, nil); err != nil {
		return err
	}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		var status struct {
			State string `json:"loadState"`
		}
		if err := client.post(ctx, "collections/get_load_state", request, &status); err != nil {
			return err
		}
		switch status.State {
		case "LoadStateLoaded":
			return nil
		case "LoadStateLoading", "LoadStateNotLoad":
		default:
			return fmt.Errorf("unexpected Milvus load state %q for %s", status.State, collection)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for Milvus collection %s: %w", collection, ctx.Err())
		case <-ticker.C:
		}
	}
}

func (client *milvusClient) verifyBuildCount(ctx context.Context, collection, buildID string, expected int) error {
	var result []struct {
		Count json.Number `json:"count(*)"`
	}
	// 先按构建 ID 数全部记录，以便发现清单之外多写的数据。
	err := client.post(ctx, "entities/query", map[string]any{
		"collectionName": collection, "filter": fmt.Sprintf("index_build_id == %q", buildID),
		"outputFields": []string{"count(*)"}, "consistencyLevel": "Strong",
	}, &result)
	if err != nil {
		return err
	}
	if len(result) != 1 {
		return fmt.Errorf("build %s: expected one Milvus count result, got %d", buildID, len(result))
	}
	count, err := result[0].Count.Int64()
	if err != nil {
		return fmt.Errorf("build %s: invalid Milvus count: %w", buildID, err)
	}
	if count != int64(expected) {
		return fmt.Errorf("build %s: Milvus has %d rows, expected %d", buildID, count, expected)
	}
	return nil
}

func (client *milvusClient) verifyBuildBatch(ctx context.Context, collection, buildID string, batch []milvusVector) error {
	ids := make([]string, 0, len(batch))
	remaining := make(map[string]milvusVector, len(batch))
	for _, vector := range batch {
		ids = append(ids, vector.VectorID)
		remaining[vector.VectorID] = vector
	}
	rows, err := client.readBuildBatch(ctx, collection, ids)
	if err != nil {
		return err
	}
	// 返回顺序可能与请求不同。按主键核对，并从待核对清单划掉已验证的条目。
	for _, row := range rows {
		expected, ok := remaining[row.VectorID]
		if !ok {
			return fmt.Errorf("build %s: unexpected or duplicate vector ID %q", buildID, row.VectorID)
		}
		if row.SegmentID != expected.SegmentID || row.OwnerID != expected.OwnerID || row.VersionID != expected.VersionID ||
			row.BuildID != expected.BuildID || row.Modality != expected.Modality || !slices.Equal(row.Vector, expected.Vector) {
			return fmt.Errorf("build %s: stored vector or metadata differs for segment %s", buildID, expected.SegmentID)
		}
		delete(remaining, row.VectorID)
	}
	if len(remaining) != 0 {
		return fmt.Errorf("build %s: missing %d expected vectors in a batch", buildID, len(remaining))
	}
	return nil
}

func (client *milvusClient) readBuildBatch(ctx context.Context, collection string, ids []string) ([]milvusVector, error) {
	var rows []milvusVector
	err := client.post(ctx, "entities/get", map[string]any{
		"collectionName": collection, "consistencyLevel": "Strong", "id": ids,
		"outputFields": []string{"vector_id", "segment_id", "owner_id", "version_id", "index_build_id", "modality", "vector"},
	}, &rows)
	return rows, err
}
