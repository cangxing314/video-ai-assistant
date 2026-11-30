package indexing

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"unicode/utf8"
)

var ErrNoPublishedTranscript = errors.New("no published transcript test build for this owner and version")

type TranscriptSearchHit struct {
	SegmentID string  `json:"segment_id"`
	StartMS   int64   `json:"start_ms"`
	EndMS     int64   `json:"end_ms"`
	Content   string  `json:"content"`
	Score     float64 `json:"score"`
}

type TranscriptSearchResult struct {
	TranscriptPublication
	Hits []TranscriptSearchHit `json:"hits"`
}

type publicationReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func SearchPublishedTranscript(ctx context.Context, db *sql.DB, endpoint, ownerID, versionID, query string, limit int) (TranscriptSearchResult, error) {
	if strings.TrimSpace(query) == "" || utf8.RuneCountInString(query) > 2000 {
		return TranscriptSearchResult{}, errors.New("query must contain 1 to 2000 characters")
	}
	if limit < 1 || limit > 50 {
		return TranscriptSearchResult{}, errors.New("search limit must be between 1 and 50")
	}
	config, hash, err := encodeTestBuildConfig()
	if err != nil {
		return TranscriptSearchResult{}, err
	}
	publication, err := readPublishedTestBuild(ctx, db, ownerID, versionID, config, hash)
	if err != nil {
		return TranscriptSearchResult{}, err
	}
	client, err := newMilvusClient(endpoint)
	if err != nil {
		return TranscriptSearchResult{}, err
	}
	if err := client.loadTestCollection(ctx); err != nil {
		return TranscriptSearchResult{}, err
	}
	scope := transcriptSearchScope{buildID: publication.BuildID, ownerID: ownerID, versionID: publication.VersionID}
	candidates, err := client.searchTranscriptVectors(ctx, scope, syntheticVector(query), limit)
	if err != nil {
		return TranscriptSearchResult{}, err
	}
	ids := make([]string, 0, limit)
	scores := make(map[string]float64, limit)
	for _, hit := range candidates {
		if !hit.inScope(scope) || hit.SegmentID == "" || hit.VectorID != buildVectorID(scope.buildID, hit.SegmentID) ||
			hit.Distance == nil || *hit.Distance < -1-cosineTolerance || *hit.Distance > 1+cosineTolerance {
			continue
		}
		if _, exists := scores[hit.SegmentID]; exists {
			continue
		}
		ids = append(ids, hit.SegmentID)
		scores[hit.SegmentID] = *hit.Distance
		if len(ids) == limit {
			break
		}
	}

	// Milvus 查询结束后，在同一个 MySQL 快照里复查发布指针和命中的字幕。
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return TranscriptSearchResult{}, err
	}
	defer tx.Rollback()
	current, err := readPublishedTestBuild(ctx, tx, ownerID, versionID, config, hash)
	if err != nil {
		return TranscriptSearchResult{}, err
	}
	if current != publication {
		return TranscriptSearchResult{}, ErrPublicationRevision
	}
	rowsByID, err := readPublishedSegments(ctx, tx, publication, ids)
	if err != nil {
		return TranscriptSearchResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return TranscriptSearchResult{}, err
	}
	result := TranscriptSearchResult{TranscriptPublication: publication, Hits: make([]TranscriptSearchHit, 0, len(rowsByID))}
	for _, id := range ids {
		if row, found := rowsByID[id]; found {
			row.Score = scores[id]
			result.Hits = append(result.Hits, row)
		}
	}
	return result, nil
}

func readPublishedTestBuild(ctx context.Context, db publicationReader, ownerID, versionID, config, hash string) (TranscriptPublication, error) {
	var publication TranscriptPublication
	err := db.QueryRowContext(ctx, `SELECT p.version_id, p.modality, p.build_id, p.revision
		FROM index_publications p
		JOIN index_builds b ON b.id = p.build_id AND b.version_id = p.version_id AND b.modality = p.modality
		JOIN video_versions vv ON vv.id = p.version_id
		JOIN videos v ON v.id = vv.video_id
		JOIN users u ON u.id = v.owner_id AND u.status = 'active'
		WHERE p.version_id = ? AND p.modality = ? AND v.owner_id = ? AND v.deleted_at IS NULL
		AND b.status = 'verified' AND b.execution_epoch = 0 AND b.collection_name = ?
		AND b.config_sha256 = ? AND b.config = CAST(? AS JSON)
		AND JSON_UNQUOTE(JSON_EXTRACT(b.manifest, '$.owner_id')) = v.owner_id`,
		versionID, transcriptModality, ownerID, testCollection, hash, config).
		Scan(&publication.VersionID, &publication.Modality, &publication.BuildID, &publication.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return TranscriptPublication{}, ErrNoPublishedTranscript
	}
	return publication, err
}

func readPublishedSegments(ctx context.Context, tx *sql.Tx, publication TranscriptPublication, ids []string) (map[string]TranscriptSearchHit, error) {
	byID := make(map[string]TranscriptSearchHit, len(ids))
	if len(ids) == 0 {
		return byID, nil
	}
	args := []any{publication.BuildID, publication.VersionID, publication.Modality}
	for _, id := range ids {
		args = append(args, id)
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	rows, err := tx.QueryContext(ctx, `SELECT s.id, s.start_ms, s.end_ms, s.content FROM segments s
		JOIN index_builds b ON b.id = ? AND b.version_id = s.version_id AND b.modality = s.modality
		WHERE s.version_id = ? AND s.modality = ? AND s.id IN (`+placeholders+`)
		AND JSON_CONTAINS(b.manifest, JSON_QUOTE(s.id), '$.segment_ids')`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var hit TranscriptSearchHit
		if err := rows.Scan(&hit.SegmentID, &hit.StartMS, &hit.EndMS, &hit.Content); err != nil {
			return nil, err
		}
		byID[hit.SegmentID] = hit
	}
	return byID, rows.Err()
}
