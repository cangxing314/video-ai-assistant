package indexing

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/google/uuid"

	"videoassistant/backend/internal/config"
	"videoassistant/backend/internal/embedding"
	"videoassistant/backend/internal/transcript"
)

type TranscriptEmbeddingBuild struct {
	Collection string `json:"collection"`
	BuildID    string `json:"build_id"`
	Model      string `json:"model"`
	Dimension  int    `json:"dimension"`
	Verified   int    `json:"verified_count"`
	Recorded   bool   `json:"recorded"`
}

type embeddingBuildConfig struct {
	BaseURL, RequestedModel, Model, Metric, IndexType, InputFormat string
	Dimension                                                      int
}

func describeEmbeddingConfig(cfg config.EmbeddingConfig, model string) embeddingBuildConfig {
	return embeddingBuildConfig{
		BaseURL: strings.TrimRight(cfg.BaseURL, "/"), RequestedModel: cfg.Model, Model: model,
		Metric: testMetric, IndexType: testIndexType, InputFormat: "transcript-text-v1", Dimension: cfg.Dimension,
	}
}

func (cfg embeddingBuildConfig) encode() (string, string, error) {
	data, err := json.Marshal(cfg)
	if err != nil {
		return "", "", err
	}
	return string(data), fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

const embeddingCollectionPrefix = "transcript_embedding_"

func BuildTranscriptEmbeddingIndex(ctx context.Context, db *sql.DB, endpoint, ownerID, versionID string, cfg config.EmbeddingConfig) (TranscriptEmbeddingBuild, error) {
	return buildTranscriptEmbeddingIndex(ctx, db, endpoint, ownerID, versionID, cfg, nil)
}

func buildTranscriptEmbeddingIndex(ctx context.Context, db *sql.DB, endpoint, ownerID, versionID string, cfg config.EmbeddingConfig,
	embed func(context.Context, *embedding.Client, string) (embedding.Result, error),
) (TranscriptEmbeddingBuild, error) {
	if cfg.Dimension < 2 || cfg.Dimension > 32768 {
		return TranscriptEmbeddingBuild{}, errors.New("Milvus FloatVector dimension must be between 2 and 32768")
	}
	milvus, err := newMilvusClient(endpoint)
	if err != nil {
		return TranscriptEmbeddingBuild{}, err
	}
	provider, err := embedding.NewClient(cfg.BaseURL, cfg.APIKey, cfg.Model, cfg.Dimension)
	if err != nil {
		return TranscriptEmbeddingBuild{}, err
	}
	embedText := provider.Embed
	if embed != nil {
		embedText = func(ctx context.Context, text string) (embedding.Result, error) { return embed(ctx, provider, text) }
	}
	segments, err := transcript.ReadSegments(ctx, db, ownerID, versionID)
	if err != nil {
		return TranscriptEmbeddingBuild{}, err
	}

	scope := transcriptBuildScope{buildID: uuid.NewString(), ownerID: ownerID, versionID: versionID}
	rows := make([]milvusVector, 0, len(segments))
	var model string
	// 先完成模型调用，避免一条字幕向量生成失败时已经开始写入 Milvus。
	for _, segment := range segments {
		result, err := embedText(ctx, segment.Text)
		if err != nil {
			return TranscriptEmbeddingBuild{}, fmt.Errorf("embed transcript segment %s: %w", segment.ID, err)
		}
		if model == "" {
			model = result.Model
		}
		if model != result.Model {
			return TranscriptEmbeddingBuild{}, fmt.Errorf("embedding provider changed model at segment %s", segment.ID)
		}
		rows = append(rows, scope.vectorRow(segment.ID, result.Vector))
	}
	current, err := transcript.ReadSegments(ctx, db, ownerID, versionID)
	if err != nil {
		return TranscriptEmbeddingBuild{}, err
	}
	if !slices.Equal(segments, current) {
		return TranscriptEmbeddingBuild{}, errors.New("transcript changed during embedding generation")
	}

	encodedConfig, configHash, err := describeEmbeddingConfig(cfg, model).encode()
	if err != nil {
		return TranscriptEmbeddingBuild{}, err
	}
	collection := embeddingCollectionPrefix + configHash
	manifest, err := describeEmbeddingManifest(ownerID, segments, rows)
	if err != nil {
		return TranscriptEmbeddingBuild{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, vectorWriteTimeout)
	defer cancel()
	if err := registerVectorWrite(ctx, db, milvus.base.String(), collection, scope); err != nil {
		return TranscriptEmbeddingBuild{}, err
	}
	if err := milvus.post(ctx, "collections/create", transcriptCollectionSchema(collection, cfg.Dimension), nil); err != nil {
		return TranscriptEmbeddingBuild{}, err
	}
	for batch := range slices.Chunk(rows, embeddingBatchSize(cfg.Dimension)) {
		if err := milvus.insertBuildBatch(ctx, collection, scope.buildID, batch); err != nil {
			return TranscriptEmbeddingBuild{}, err
		}
	}
	if err := completeVectorWrite(ctx, db, scope.buildID); err != nil {
		return TranscriptEmbeddingBuild{}, err
	}
	if err := milvus.verifyEmbeddingBuild(ctx, collection, scope, cfg.Dimension, manifest); err != nil {
		return TranscriptEmbeddingBuild{}, fmt.Errorf("verify build %s in %s: %w", scope.buildID, collection, err)
	}
	encodedManifest, err := json.Marshal(manifest)
	if err != nil {
		return TranscriptEmbeddingBuild{}, err
	}
	build := verifiedTranscriptBuild{
		id: scope.buildID, versionID: versionID, modality: transcriptModality, collection: collection,
		config: encodedConfig, configHash: configHash, manifest: string(encodedManifest), count: len(rows),
	}
	if err := recordEmbeddingBuild(ctx, db, build, manifest); err != nil {
		return TranscriptEmbeddingBuild{}, fmt.Errorf("record build %s: %w", scope.buildID, err)
	}
	return TranscriptEmbeddingBuild{
		Collection: collection, BuildID: scope.buildID, Model: model, Dimension: cfg.Dimension, Verified: len(rows),
		Recorded: true,
	}, nil
}

func describeEmbeddingManifest(ownerID string, segments []transcript.Segment, rows []milvusVector) (transcriptBuildManifest, error) {
	hash, err := transcript.Digest(segments)
	if err != nil {
		return transcriptBuildManifest{}, err
	}
	manifest := transcriptBuildManifest{
		OwnerID: ownerID, TranscriptSHA256: hash, SegmentIDs: make([]string, len(rows)), VectorSHA256: make([]string, len(rows)),
	}
	for i, row := range rows {
		manifest.SegmentIDs[i] = row.SegmentID
		manifest.VectorSHA256[i] = vectorHash(row.Vector)
	}
	return manifest, nil
}

func vectorHash(vector []float32) string {
	data := make([]byte, 4*len(vector))
	for i, component := range vector {
		if component != 0 {
			binary.LittleEndian.PutUint32(data[i*4:], math.Float32bits(component))
		}
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func embeddingBatchSize(dimension int) int {
	// 读回包含完整向量，按维度缩小批次以控制响应大小。
	return min(testBatchSize, max(1, 16384/dimension))
}
