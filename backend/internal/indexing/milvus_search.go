package indexing

import (
	"context"
	"fmt"
	"math"
)

const cosineTolerance = 1e-6

type transcriptBuildScope struct {
	buildID, ownerID, versionID string
}

func (scope transcriptBuildScope) filter() string {
	return fmt.Sprintf("index_build_id == %q and owner_id == %q and version_id == %q and modality == %q",
		scope.buildID, scope.ownerID, scope.versionID, transcriptModality)
}

type milvusSearchHit struct {
	milvusVector
	Distance *float64 `json:"distance"`
}

func (hit milvusSearchHit) inScope(scope transcriptBuildScope) bool {
	return hit.BuildID == scope.buildID && hit.OwnerID == scope.ownerID &&
		hit.VersionID == scope.versionID && hit.Modality == transcriptModality
}

func (client *milvusClient) searchTranscriptVectors(ctx context.Context, collection string, scope transcriptBuildScope, query []float32, limit int) ([]milvusSearchHit, error) {
	var hits []milvusSearchHit
	err := client.post(ctx, "entities/search", map[string]any{
		"collectionName": collection, "data": [][]float32{query}, "annsField": "vector",
		"limit": limit, "consistencyLevel": "Strong", "searchParams": map[string]string{"metric_type": testMetric},
		"filter":       scope.filter(),
		"outputFields": []string{"vector_id", "segment_id", "owner_id", "version_id", "index_build_id", "modality"},
	}, &hits)
	return hits, err
}

func (client *milvusClient) verifyTestBuildSearch(ctx context.Context, buildID string, input TranscriptInput) (string, error) {
	scope := transcriptBuildScope{buildID: buildID, ownerID: input.OwnerID, versionID: input.VersionID}
	query := input.Segments[0].Vector
	hits, err := client.searchTranscriptVectors(ctx, testCollection, scope, query[:], 1)
	if err != nil {
		return "", fmt.Errorf("build %s: check Milvus search: %w", buildID, err)
	}
	if len(hits) != 1 {
		return "", fmt.Errorf("build %s: expected one search hit, got %d", buildID, len(hits))
	}
	hit := hits[0]
	if !hit.inScope(scope) {
		return "", fmt.Errorf("build %s: search hit has unexpected scope for segment %q", buildID, hit.SegmentID)
	}
	// 查询向量来自本批字幕。相同方向的向量会并列，命中其中一条即可。
	for _, segment := range input.Segments {
		if segment.SegmentID != hit.SegmentID || buildVectorID(buildID, segment.SegmentID) != hit.VectorID {
			continue
		}
		if hit.Distance != nil && math.Abs(1-*hit.Distance) <= cosineTolerance &&
			math.Abs(1-cosineSimilarity(query, segment.Vector)) <= cosineTolerance {
			return hit.SegmentID, nil
		}
		break
	}
	return "", fmt.Errorf("build %s: search did not return an expected nearest segment, got %q", buildID, hit.SegmentID)
}

func cosineSimilarity(a, b [testDimension]float32) float64 {
	var dot, aNorm, bNorm float64
	for i := range a {
		x, y := float64(a[i]), float64(b[i])
		dot += x * y
		aNorm += x * x
		bNorm += y * y
	}
	if aNorm == 0 || bNorm == 0 {
		return 0
	}
	return dot / math.Sqrt(aNorm*bNorm)
}
