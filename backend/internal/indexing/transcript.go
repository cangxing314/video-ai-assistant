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

type transcriptSegment struct {
	ID, Text       string
	Ordinal        uint32
	StartMS, EndMS int64
}

func PrepareTranscript(ctx context.Context, db transcriptReader, ownerID, versionID string) (TranscriptInput, error) {
	segments, err := readTranscriptSegments(ctx, db, ownerID, versionID)
	if err != nil {
		return TranscriptInput{}, err
	}
	return prepareTestTranscript(ownerID, versionID, segments), nil
}

func prepareTestTranscript(ownerID, versionID string, segments []transcriptSegment) TranscriptInput {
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

func readTranscriptSegments(ctx context.Context, db transcriptReader, ownerID, versionID string) ([]transcriptSegment, error) {
	rows, err := db.QueryContext(ctx, `SELECT s.id, s.ordinal, s.content, s.start_ms, s.end_ms
		FROM segments s
		JOIN video_versions vv ON vv.id = s.version_id
		JOIN videos v ON v.id = vv.video_id
		JOIN users u ON u.id = v.owner_id AND u.status = 'active'
		WHERE s.version_id = ? AND v.owner_id = ? AND v.deleted_at IS NULL AND s.modality = ?
		ORDER BY s.ordinal`, versionID, ownerID, transcriptModality)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var segments []transcriptSegment
	for rows.Next() {
		var segment transcriptSegment
		if err := rows.Scan(&segment.ID, &segment.Ordinal, &segment.Text, &segment.StartMS, &segment.EndMS); err != nil {
			return nil, err
		}
		segments = append(segments, segment)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(segments) == 0 {
		return nil, ErrNoTranscript
	}
	return segments, nil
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
