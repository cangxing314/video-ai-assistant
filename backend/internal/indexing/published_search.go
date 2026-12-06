package indexing

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"videoassistant/backend/internal/config"
	"videoassistant/backend/internal/embedding"
	"videoassistant/backend/internal/transcript"
)

var (
	ErrNoPublishedTranscript   = errors.New("no published transcript build for this owner and version")
	ErrEmbeddingConfigMismatch = errors.New("embedding settings do not match the published build")
)

const MaxTranscriptSearchHits = 50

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

type publishedTranscriptBuild struct {
	TranscriptPublication
	collection, config, configHash string
}

func SearchPublishedTranscript(ctx context.Context, db *sql.DB, endpoint, ownerID, versionID, query string, limit int) (TranscriptSearchResult, error) {
	return SearchPublishedTranscriptWithOptions(ctx, db, ownerID, versionID, TranscriptSearchOptions{
		MilvusEndpoint: endpoint, Query: query, Limit: limit,
	})
}

func SearchPublishedEmbeddingTranscript(ctx context.Context, db *sql.DB, endpoint, ownerID, versionID, query string, limit int, cfg config.EmbeddingConfig) (TranscriptSearchResult, error) {
	return SearchPublishedTranscriptWithOptions(ctx, db, ownerID, versionID, TranscriptSearchOptions{
		MilvusEndpoint: endpoint, Query: query, Limit: limit, Embedding: &cfg,
	})
}

func SearchPublishedTranscriptWithOptions(ctx context.Context, db *sql.DB, ownerID, versionID string, options TranscriptSearchOptions) (TranscriptSearchResult, error) {
	if err := options.Validate(); err != nil {
		return TranscriptSearchResult{}, err
	}
	build, err := readPublishedBuild(ctx, db, ownerID, versionID)
	if err != nil {
		return TranscriptSearchResult{}, err
	}
	candidates, err := searchTranscriptCandidates(ctx, ownerID, options, build)
	if err != nil {
		return TranscriptSearchResult{}, err
	}

	// Milvus 查询结束后，在同一个 MySQL 快照里复查发布指针和命中的字幕。
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return TranscriptSearchResult{}, err
	}
	defer tx.Rollback()
	current, err := readPublishedBuild(ctx, tx, ownerID, versionID)
	if err != nil {
		return TranscriptSearchResult{}, err
	}
	if current != build {
		return TranscriptSearchResult{}, ErrPublicationRevision
	}
	result, err := candidates.resolve(ctx, tx, build.TranscriptPublication)
	if err != nil {
		return TranscriptSearchResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return TranscriptSearchResult{}, err
	}
	return result, nil
}

func validateTranscriptSearch(query string, limit int) error {
	if err := ValidateTranscriptQuery(query); err != nil {
		return err
	}
	if limit < 1 || limit > MaxTranscriptSearchHits {
		return errors.New("search limit must be between 1 and 50")
	}
	return nil
}

func ValidateTranscriptQuery(query string) error {
	if !utf8.ValidString(query) || strings.TrimSpace(query) == "" || utf8.RuneCountInString(query) > 2000 {
		return errors.New("query must contain 1 to 2000 characters")
	}
	return nil
}

type transcriptCandidates struct {
	ids         []string
	scores      map[string]float64
	hybridQuery string
	limit       int
}

func searchTranscriptCandidates(ctx context.Context, ownerID string, options TranscriptSearchOptions, build publishedTranscriptBuild) (transcriptCandidates, error) {
	client, err := newMilvusClient(options.MilvusEndpoint)
	if err != nil {
		return transcriptCandidates{}, err
	}
	vector, err := build.queryVector(ctx, options)
	if err != nil {
		return transcriptCandidates{}, err
	}
	if err := client.loadCollection(ctx, build.collection); err != nil {
		return transcriptCandidates{}, err
	}
	scope := transcriptBuildScope{buildID: build.BuildID, ownerID: ownerID, versionID: build.VersionID}
	candidates, err := client.searchTranscriptVectors(ctx, build.collection, scope, vector, options.Limit)
	if err != nil {
		return transcriptCandidates{}, err
	}
	ids := make([]string, 0, options.Limit)
	scores := make(map[string]float64, options.Limit)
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
		if len(ids) == options.Limit {
			break
		}
	}
	result := transcriptCandidates{ids: ids, scores: scores, limit: options.Limit}
	if options.Hybrid {
		result.hybridQuery = options.Query
	}
	return result, nil
}

func (c transcriptCandidates) resolve(ctx context.Context, db transcript.Reader, publication TranscriptPublication) (TranscriptSearchResult, error) {
	rowsByID, err := readPublishedSegments(ctx, db, publication, c.ids)
	if err != nil {
		return TranscriptSearchResult{}, err
	}
	result := TranscriptSearchResult{TranscriptPublication: publication, Hits: make([]TranscriptSearchHit, 0, len(rowsByID))}
	for _, id := range c.ids {
		if row, found := rowsByID[id]; found {
			row.Score = c.scores[id]
			result.Hits = append(result.Hits, row)
		}
	}
	if c.hybridQuery != "" {
		hits, err := hybridTranscriptHits(ctx, db, publication, result.Hits, c.hybridQuery, c.limit)
		if err != nil {
			return TranscriptSearchResult{}, err
		}
		result.Hits = hits
	}
	return result, nil
}

func (build publishedTranscriptBuild) queryVector(ctx context.Context, options TranscriptSearchOptions) ([]float32, error) {
	query, cfg := options.Query, options.Embedding
	if build.collection == testCollection {
		var settings testBuildConfig
		decoder := json.NewDecoder(strings.NewReader(build.config))
		decoder.DisallowUnknownFields()
		_, hash, err := encodeTestBuildConfig()
		if cfg != nil || err != nil || hash != build.configHash || decoder.Decode(&settings) != nil ||
			settings != (testBuildConfig{Embedder: testEmbedder, Dimension: testDimension, Metric: testMetric, IndexType: testIndexType}) {
			return nil, ErrNoPublishedTranscript
		}
		vector := syntheticVector(query)
		return vector[:], nil
	}
	if cfg == nil {
		return nil, ErrEmbeddingConfigMismatch
	}
	settings, err := decodeEmbeddingConfig(build.config, build.configHash, build.collection)
	if err != nil {
		return nil, err
	}
	if settings != describeEmbeddingConfig(*cfg, settings.Model) {
		return nil, ErrEmbeddingConfigMismatch
	}
	provider, err := embedding.NewClient(cfg.BaseURL, cfg.APIKey, cfg.Model, cfg.Dimension)
	if err != nil {
		return nil, err
	}
	embed := provider.Embed
	if options.EmbedQuery != nil {
		embed = func(ctx context.Context, query string) (embedding.Result, error) {
			return options.EmbedQuery(ctx, provider, query)
		}
	}
	result, err := embed(ctx, query)
	if err != nil {
		return nil, err
	}
	if result.Model != settings.Model {
		return nil, ErrEmbeddingConfigMismatch
	}
	return result.Vector, nil
}

func readPublishedBuild(ctx context.Context, db publicationReader, ownerID, versionID string) (publishedTranscriptBuild, error) {
	var build publishedTranscriptBuild
	err := db.QueryRowContext(ctx, `SELECT p.version_id, p.modality, p.build_id, p.revision, b.collection_name, b.config, b.config_sha256
		FROM `+publishedTranscriptBuilds+`
		JOIN video_versions vv ON vv.id = p.version_id
		JOIN videos v ON v.id = vv.video_id
		JOIN users u ON u.id = v.owner_id AND u.status = 'active'
		WHERE p.version_id = ? AND v.owner_id = ? AND v.deleted_at IS NULL AND `+eligiblePublishedTranscript,
		versionID, ownerID).
		Scan(&build.VersionID, &build.Modality, &build.BuildID, &build.Revision, &build.collection, &build.config, &build.configHash)
	if errors.Is(err, sql.ErrNoRows) {
		return publishedTranscriptBuild{}, ErrNoPublishedTranscript
	}
	return build, err
}

func readPublishedSegments(ctx context.Context, db transcript.Reader, publication TranscriptPublication, ids []string) (map[string]TranscriptSearchHit, error) {
	byID := make(map[string]TranscriptSearchHit, len(ids))
	if len(ids) == 0 {
		return byID, nil
	}
	args := []any{publication.BuildID, publication.VersionID, publication.Modality}
	for _, id := range ids {
		args = append(args, id)
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	rows, err := db.QueryContext(ctx, `SELECT s.id, s.start_ms, s.end_ms, s.content FROM segments s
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
