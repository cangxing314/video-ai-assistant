package indexing

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

var ErrTestBuildConflict = errors.New("build ID already has a different record")

type testBuildConfig struct {
	Embedder  string `json:"embedder"`
	Dimension int    `json:"dimension"`
	Metric    string `json:"metric"`
	IndexType string `json:"index_type"`
}

type testBuildManifest struct {
	OwnerID    string   `json:"owner_id"`
	SegmentIDs []string `json:"segment_ids"`
}

type verifiedTestBuild struct {
	id, versionID, modality, collection string
	config, configHash, manifest        string
	count                               int
}

func RecordTranscriptTestBuild(ctx context.Context, db *sql.DB, endpoint, buildID string, input TranscriptInput) (TestBuildVerification, error) {
	verification, err := VerifyTranscriptTestBuild(ctx, endpoint, buildID, input)
	if err != nil {
		return TestBuildVerification{}, err
	}
	if err := saveVerifiedTestBuild(ctx, db, input, verification); err != nil {
		return TestBuildVerification{}, fmt.Errorf("record build %s: %w", verification.BuildID, err)
	}
	verification.Recorded = true
	return verification, nil
}

func saveVerifiedTestBuild(ctx context.Context, db *sql.DB, input TranscriptInput, verification TestBuildVerification) error {
	build, err := describeVerifiedTestBuild(input, verification)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockBuildInput(ctx, tx, input); err != nil {
		return err
	}

	// 手动测试构建没有 Worker 执行租约，使用 epoch 0。
	_, err = tx.ExecContext(ctx, `INSERT INTO index_builds
		(id, version_id, modality, execution_epoch, config_sha256, config, collection_name, manifest, status, expected_count)
		VALUES (?, ?, ?, 0, ?, ?, ?, ?, 'verified', ?)
		ON DUPLICATE KEY UPDATE id = index_builds.id`, build.id, build.versionID, build.modality,
		build.configHash, build.config, build.collection, build.manifest, build.count)
	if err != nil {
		return err
	}
	match, err := build.lockMatchingRow(ctx, tx)
	if err != nil {
		return err
	}
	if !match {
		return ErrTestBuildConflict
	}
	return tx.Commit()
}

func describeVerifiedTestBuild(input TranscriptInput, verification TestBuildVerification) (verifiedTestBuild, error) {
	config, configHash, err := encodeTestBuildConfig()
	if err != nil {
		return verifiedTestBuild{}, err
	}
	manifest := testBuildManifest{OwnerID: input.OwnerID, SegmentIDs: make([]string, len(input.Segments))}
	for i, segment := range input.Segments {
		manifest.SegmentIDs[i] = segment.SegmentID
	}
	manifestJSON, err := json.Marshal(manifest)
	if err != nil {
		return verifiedTestBuild{}, err
	}
	return verifiedTestBuild{
		id: verification.BuildID, versionID: input.VersionID, modality: input.Modality, collection: verification.Collection,
		config: config, configHash: configHash, manifest: string(manifestJSON), count: verification.Verified,
	}, nil
}

func encodeTestBuildConfig() (string, string, error) {
	config, err := json.Marshal(testBuildConfig{
		Embedder: testEmbedder, Dimension: testDimension, Metric: testMetric, IndexType: testIndexType,
	})
	if err != nil {
		return "", "", err
	}
	return string(config), fmt.Sprintf("%x", sha256.Sum256(config)), nil
}

func lockBuildInput(ctx context.Context, tx *sql.Tx, input TranscriptInput) error {
	// Milvus 请求在事务之外。写库前锁定视频行，再核对这次验证用到的片段。
	var videoID string
	err := tx.QueryRowContext(ctx, `SELECT v.id FROM videos v JOIN video_versions vv ON vv.video_id = v.id
		WHERE vv.id = ? AND v.owner_id = ? AND v.deleted_at IS NULL FOR UPDATE`, input.VersionID, input.OwnerID).Scan(&videoID)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNoTranscript
	}
	if err != nil {
		return err
	}
	current, err := PrepareTranscript(ctx, tx, input.OwnerID, input.VersionID)
	if err != nil {
		return err
	}
	if !slices.Equal(current.Segments, input.Segments) {
		return errors.New("transcript changed during build verification")
	}
	return nil
}

func (build verifiedTestBuild) lockMatchingRow(ctx context.Context, tx *sql.Tx) (bool, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM index_builds
		WHERE id = ? AND version_id = ? AND modality = ? AND execution_epoch = 0 AND config_sha256 = ?
		AND config = CAST(? AS JSON) AND collection_name = ? AND manifest = CAST(? AS JSON)
		AND status = 'verified' AND expected_count = ? FOR UPDATE`, build.id, build.versionID, build.modality,
		build.configHash, build.config, build.collection, build.manifest, build.count).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}
