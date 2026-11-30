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
	if err := client.loadTestCollection(ctx); err != nil {
		return TestBuildVerification{}, err
	}
	buildID = id.String()
	if err := client.verifyTestBuildCount(ctx, buildID, len(input.Segments)); err != nil {
		return TestBuildVerification{}, err
	}
	for batch := range slices.Chunk(input.Segments, testBatchSize) {
		if err := client.verifyTestBuildBatch(ctx, buildID, input, batch); err != nil {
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

func (client *milvusClient) loadTestCollection(ctx context.Context) error {
	request := map[string]string{"collectionName": testCollection}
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
			return fmt.Errorf("unexpected Milvus load state %q for %s", status.State, testCollection)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for Milvus collection %s: %w", testCollection, ctx.Err())
		case <-ticker.C:
		}
	}
}

func (client *milvusClient) verifyTestBuildCount(ctx context.Context, buildID string, expected int) error {
	var result []struct {
		Count json.Number `json:"count(*)"`
	}
	// 先按构建 ID 数全部记录，以便发现清单之外多写的数据。
	err := client.post(ctx, "entities/query", map[string]any{
		"collectionName": testCollection, "filter": fmt.Sprintf("index_build_id == %q", buildID),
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

func (client *milvusClient) verifyTestBuildBatch(ctx context.Context, buildID string, input TranscriptInput, batch []SegmentVector) error {
	ids := make([]string, 0, len(batch))
	remaining := make(map[string]SegmentVector, len(batch))
	for _, segment := range batch {
		id := buildVectorID(buildID, segment.SegmentID)
		ids = append(ids, id)
		remaining[id] = segment
	}
	var rows []milvusVector
	err := client.post(ctx, "entities/get", map[string]any{
		"collectionName": testCollection, "consistencyLevel": "Strong", "id": ids,
		"outputFields": []string{"vector_id", "segment_id", "owner_id", "version_id", "index_build_id", "modality", "vector"},
	}, &rows)
	if err != nil {
		return err
	}
	// 返回顺序可能与请求不同。按主键核对，并从待核对清单划掉已验证的条目。
	for _, row := range rows {
		segment, ok := remaining[row.VectorID]
		if !ok {
			return fmt.Errorf("build %s: unexpected or duplicate vector ID %q", buildID, row.VectorID)
		}
		if row.SegmentID != segment.SegmentID || row.OwnerID != input.OwnerID || row.VersionID != input.VersionID ||
			row.BuildID != buildID || row.Modality != input.Modality || !slices.Equal(row.Vector, segment.Vector[:]) {
			return fmt.Errorf("build %s: stored vector or metadata differs for segment %s", buildID, segment.SegmentID)
		}
		delete(remaining, row.VectorID)
	}
	if len(remaining) != 0 {
		return fmt.Errorf("build %s: missing %d expected vectors in a batch", buildID, len(remaining))
	}
	return nil
}
