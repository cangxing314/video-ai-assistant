package indexing

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
)

const (
	transcriptModality = "transcript"
	testDimension      = 4
	testEmbedder       = "synthetic-sha256-v1"
	testMetric         = "COSINE"
	testIndexType      = "FLAT"
)

var ErrNoTranscript = errors.New("no transcript segments for this owner and version")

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

type transcriptReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func PrepareTranscript(ctx context.Context, db transcriptReader, ownerID, versionID string) (TranscriptInput, error) {
	rows, err := db.QueryContext(ctx, `SELECT s.id, s.ordinal, s.content
		FROM segments s
		JOIN video_versions vv ON vv.id = s.version_id
		JOIN videos v ON v.id = vv.video_id
		WHERE s.version_id = ? AND v.owner_id = ? AND v.deleted_at IS NULL AND s.modality = ?
		ORDER BY s.ordinal`, versionID, ownerID, transcriptModality)
	if err != nil {
		return TranscriptInput{}, err
	}
	defer rows.Close()

	input := TranscriptInput{
		OwnerID: ownerID, VersionID: versionID, Modality: transcriptModality,
		Embedder: testEmbedder, Dimension: testDimension, Metric: testMetric,
	}
	for rows.Next() {
		var segment SegmentVector
		var text string
		if err := rows.Scan(&segment.SegmentID, &segment.Ordinal, &text); err != nil {
			return TranscriptInput{}, err
		}
		segment.Vector = syntheticVector(text)
		input.Segments = append(input.Segments, segment)
	}
	if err := rows.Err(); err != nil {
		return TranscriptInput{}, err
	}
	if len(input.Segments) == 0 {
		return TranscriptInput{}, ErrNoTranscript
	}
	return input, nil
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
