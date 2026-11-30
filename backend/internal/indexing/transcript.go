package indexing

import (
	"context"
	"crypto/sha256"

	"videoassistant/backend/internal/transcript"
)

const (
	transcriptModality = transcript.Modality
	testDimension      = 4
	testEmbedder       = "synthetic-sha256-v1"
	testMetric         = "COSINE"
	testIndexType      = "FLAT"
)

var ErrNoTranscript = transcript.ErrNoTranscript

type TranscriptInput struct {
	OwnerID   string          `json:"owner_id"`
	VersionID string          `json:"version_id"`
	Modality  string          `json:"modality"`
	Embedder  string          `json:"embedder"`
	Dimension int             `json:"dimension"`
	Metric    string          `json:"metric"`
	Segments  []SegmentVector `json:"segments"`
}

type SegmentVector struct {
	SegmentID string                 `json:"segment_id"`
	Ordinal   uint32                 `json:"ordinal"`
	Vector    [testDimension]float32 `json:"vector"`
}

func PrepareTranscript(ctx context.Context, db transcript.Reader, ownerID, versionID string) (TranscriptInput, error) {
	segments, err := transcript.ReadSegments(ctx, db, ownerID, versionID)
	if err != nil {
		return TranscriptInput{}, err
	}
	return prepareTestTranscript(ownerID, versionID, segments), nil
}

func prepareTestTranscript(ownerID, versionID string, segments []transcript.Segment) TranscriptInput {
	input := TranscriptInput{
		OwnerID: ownerID, VersionID: versionID, Modality: transcriptModality,
		Embedder: testEmbedder, Dimension: testDimension, Metric: testMetric,
		Segments: make([]SegmentVector, 0, len(segments)),
	}
	for _, segment := range segments {
		input.Segments = append(input.Segments, SegmentVector{
			SegmentID: segment.ID, Ordinal: segment.Ordinal, Vector: syntheticVector(segment.Text),
		})
	}
	return input
}

func syntheticVector(text string) [testDimension]float32 {
	digest := sha256.Sum256([]byte(text))
	var vector [testDimension]float32
	// 取摘要的前四个字节，各自映射到 (-1, 1)，方便复现同一份索引输入。
	for i := range vector {
		vector[i] = (float32(digest[i])+0.5)/128 - 1
	}
	return vector
}
