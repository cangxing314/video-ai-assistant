package indexing

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"

	"videoassistant/backend/internal/transcript"
)

func recordEmbeddingBuild(ctx context.Context, db *sql.DB, build verifiedTranscriptBuild, manifest transcriptBuildManifest) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockEmbeddingBuildInput(ctx, tx, build.versionID, manifest); err != nil {
		return err
	}
	if err := build.save(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func PublishTranscriptEmbeddingBuild(ctx context.Context, db *sql.DB, endpoint, ownerID, versionID, buildID string, expectedRevision uint64) (TranscriptPublication, error) {
	build, manifest, dimension, err := readVerifiedEmbeddingBuild(ctx, db, ownerID, versionID, buildID)
	if err != nil {
		return TranscriptPublication{}, err
	}
	client, err := newMilvusClient(endpoint)
	if err != nil {
		return TranscriptPublication{}, err
	}
	scope := transcriptBuildScope{buildID: build.id, ownerID: ownerID, versionID: versionID}
	if err := client.verifyEmbeddingBuild(ctx, build.collection, scope, dimension, manifest); err != nil {
		return TranscriptPublication{}, fmt.Errorf("reverify build %s in %s: %w", build.id, build.collection, err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return TranscriptPublication{}, err
	}
	defer tx.Rollback()
	if err := lockEmbeddingBuildInput(ctx, tx, versionID, manifest); err != nil {
		return TranscriptPublication{}, err
	}
	publication, err := publishVerifiedBuild(ctx, tx, build, expectedRevision)
	if err != nil {
		return TranscriptPublication{}, err
	}
	if err := tx.Commit(); err != nil {
		return TranscriptPublication{}, err
	}
	return publication, nil
}

func readVerifiedEmbeddingBuild(ctx context.Context, db *sql.DB, ownerID, versionID, buildID string) (verifiedTranscriptBuild, transcriptBuildManifest, int, error) {
	build := verifiedTranscriptBuild{id: buildID, versionID: versionID, modality: transcriptModality}
	err := db.QueryRowContext(ctx, `SELECT b.collection_name, b.config, b.config_sha256, b.manifest, b.expected_count
		FROM index_builds b
		JOIN video_versions vv ON vv.id = b.version_id
		JOIN videos v ON v.id = vv.video_id
		JOIN users u ON u.id = v.owner_id AND u.status = 'active'
		WHERE b.id = ? AND b.version_id = ? AND b.modality = ?
		AND b.status = 'verified' AND b.execution_epoch = 0 AND v.owner_id = ? AND v.deleted_at IS NULL`,
		buildID, versionID, transcriptModality, ownerID).
		Scan(&build.collection, &build.config, &build.configHash, &build.manifest, &build.count)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrVerifiedBuildRequired
	}
	if err != nil {
		return verifiedTranscriptBuild{}, transcriptBuildManifest{}, 0, err
	}
	settings, err := decodeEmbeddingConfig(build.config, build.configHash, build.collection)
	if err != nil {
		return verifiedTranscriptBuild{}, transcriptBuildManifest{}, 0, err
	}
	var manifest transcriptBuildManifest
	if err := json.Unmarshal([]byte(build.manifest), &manifest); err != nil ||
		manifest.OwnerID != ownerID || manifest.TranscriptSHA256 == "" || build.count < 1 ||
		len(manifest.SegmentIDs) != build.count || len(manifest.VectorSHA256) != build.count {
		return verifiedTranscriptBuild{}, transcriptBuildManifest{}, 0, ErrVerifiedBuildRequired
	}
	return build, manifest, settings.Dimension, nil
}

func decodeEmbeddingConfig(data, hash, collection string) (embeddingBuildConfig, error) {
	var settings embeddingBuildConfig
	if err := json.Unmarshal([]byte(data), &settings); err != nil || settings.Dimension < 2 || settings.Dimension > 32768 ||
		settings.BaseURL == "" || settings.RequestedModel == "" || settings.Model == "" ||
		settings.Metric != testMetric || settings.IndexType != testIndexType || settings.InputFormat != "transcript-text-v1" {
		return embeddingBuildConfig{}, ErrVerifiedBuildRequired
	}
	_, expected, err := settings.encode()
	if err != nil || expected != hash || collection != embeddingCollectionPrefix+hash {
		return embeddingBuildConfig{}, ErrVerifiedBuildRequired
	}
	return settings, nil
}

func lockEmbeddingBuildInput(ctx context.Context, tx *sql.Tx, versionID string, manifest transcriptBuildManifest) error {
	segments, err := lockTranscript(ctx, tx, manifest.OwnerID, versionID)
	if err != nil {
		return err
	}
	hash, err := transcript.Digest(segments)
	if err != nil {
		return err
	}
	if hash != manifest.TranscriptSHA256 {
		return errors.New("transcript changed during build verification")
	}
	return nil
}

func (client *milvusClient) verifyEmbeddingBuild(ctx context.Context, collection string, scope transcriptBuildScope, dimension int, manifest transcriptBuildManifest) error {
	if err := client.loadCollection(ctx, collection); err != nil {
		return err
	}
	if err := client.verifyBuildCount(ctx, collection, scope.buildID, len(manifest.SegmentIDs)); err != nil {
		return err
	}
	// Milvus 返回顺序不固定，按主键查清单里的原始向量摘要。
	expected := make(map[string]string, len(manifest.SegmentIDs))
	for i, segmentID := range manifest.SegmentIDs {
		expected[segmentID] = manifest.VectorSHA256[i]
	}
	var query []float32
	for batch := range slices.Chunk(manifest.SegmentIDs, embeddingBatchSize(dimension)) {
		ids := make([]string, 0, len(batch))
		for _, segmentID := range batch {
			ids = append(ids, buildVectorID(scope.buildID, segmentID))
		}
		rows, err := client.readBuildBatch(ctx, collection, ids)
		if err != nil {
			return err
		}
		for _, row := range rows {
			hash, ok := expected[row.SegmentID]
			if !ok || !slices.Contains(batch, row.SegmentID) || row.VectorID != buildVectorID(scope.buildID, row.SegmentID) ||
				row.BuildID != scope.buildID || row.OwnerID != scope.ownerID || row.VersionID != scope.versionID ||
				row.Modality != transcriptModality || len(row.Vector) != dimension || vectorHash(row.Vector) != hash {
				return fmt.Errorf("stored vector or metadata differs for segment %s", row.SegmentID)
			}
			if query == nil {
				query = row.Vector
			}
			delete(expected, row.SegmentID)
		}
	}
	if len(expected) != 0 || query == nil {
		return fmt.Errorf("missing %d expected vectors", len(expected))
	}
	hits, err := client.searchTranscriptVectors(ctx, collection, scope, query, 1)
	if err != nil {
		return err
	}
	if len(hits) == 1 {
		hit := hits[0]
		if hit.inScope(scope) && slices.Contains(manifest.SegmentIDs, hit.SegmentID) &&
			hit.VectorID == buildVectorID(scope.buildID, hit.SegmentID) &&
			hit.Distance != nil && math.Abs(1-*hit.Distance) <= cosineTolerance {
			return nil
		}
	}
	return errors.New("embedding build did not return an expected nearest segment")
}
