package indexing

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"videoassistant/backend/internal/config"
	"videoassistant/backend/internal/embedding"
)

type TranscriptIndexer struct {
	endpoint string
	settings *config.EmbeddingConfig
	key      string
}

func ConfiguredTranscriptIndexer(envFile string) (*TranscriptIndexer, error) {
	settings, enabled, err := config.LoadAutomaticIndex(envFile)
	if err != nil || !enabled {
		return nil, err
	}
	endpoint, err := config.LoadMilvusEndpoint(envFile)
	if err != nil {
		return nil, err
	}
	return NewTranscriptIndexer(endpoint, settings)
}

func NewTranscriptIndexer(endpoint string, settings *config.EmbeddingConfig) (*TranscriptIndexer, error) {
	client, err := newMilvusClient(endpoint)
	if err != nil {
		return nil, err
	}
	indexer := &TranscriptIndexer{endpoint: strings.TrimRight(client.base.String(), "/")}
	var profile any = testEmbedder
	if settings != nil {
		if settings.Dimension < 2 || settings.Dimension > 32768 {
			return nil, errors.New("Milvus FloatVector dimension must be between 2 and 32768")
		}
		if _, err := embedding.NewClient(settings.BaseURL, settings.APIKey, settings.Model, settings.Dimension); err != nil {
			return nil, err
		}
		copy := *settings
		indexer.settings = &copy
		profile = describeEmbeddingConfig(copy, copy.Model)
	}
	data, err := json.Marshal([]any{indexer.endpoint, profile})
	if err != nil {
		return nil, err
	}
	indexer.key = fmt.Sprintf("%x", sha256.Sum256(data))
	return indexer, nil
}

func (i *TranscriptIndexer) Key() string {
	if i == nil {
		return ""
	}
	return i.key
}

func (i *TranscriptIndexer) Build(ctx context.Context, db *sql.DB, owner, version string,
	embed func(context.Context, *embedding.Client, string) (embedding.Result, error),
) (string, error) {
	if i.settings != nil {
		build, err := buildTranscriptEmbeddingIndex(ctx, db, i.endpoint, owner, version, *i.settings, embed)
		return build.BuildID, err
	}
	input, err := PrepareTranscript(ctx, db, owner, version)
	if err != nil {
		return "", err
	}
	build, err := WriteTranscriptTestBuild(ctx, db, i.endpoint, input)
	if err != nil {
		return "", err
	}
	_, err = RecordTranscriptTestBuild(ctx, db, i.endpoint, build.BuildID, input)
	return build.BuildID, err
}

type PublicationDraft struct {
	build     verifiedTranscriptBuild
	testInput *TranscriptInput
	manifest  transcriptBuildManifest
}

func (i *TranscriptIndexer) PreparePublication(ctx context.Context, db *sql.DB, owner, version, id string) (*PublicationDraft, error) {
	if i.settings == nil {
		input, err := PrepareTranscript(ctx, db, owner, version)
		if err != nil {
			return nil, err
		}
		verified, err := VerifyTranscriptTestBuild(ctx, i.endpoint, id, input)
		if err != nil {
			return nil, err
		}
		build, err := describeVerifiedTestBuild(input, verified)
		if err != nil {
			return nil, err
		}
		return &PublicationDraft{build: build, testInput: &input}, nil
	}
	build, manifest, dimension, err := readVerifiedEmbeddingBuild(ctx, db, owner, version, id)
	if err != nil {
		return nil, err
	}
	client, err := newMilvusClient(i.endpoint)
	if err != nil {
		return nil, err
	}
	scope := transcriptBuildScope{buildID: id, ownerID: owner, versionID: version}
	if err := client.verifyEmbeddingBuild(ctx, build.collection, scope, dimension, manifest); err != nil {
		return nil, err
	}
	return &PublicationDraft{build: build, manifest: manifest}, nil
}

// StoreFirst publishes inside the caller's fenced task transaction. An index
// already published by an operator keeps its revision and remains active.
func (d *PublicationDraft) StoreFirst(ctx context.Context, tx *sql.Tx, owner, version, id string) error {
	if d.build.id != id || d.build.versionID != version {
		return ErrVerifiedBuildRequired
	}
	var err error
	if d.testInput != nil {
		if d.testInput.OwnerID != owner {
			return ErrVerifiedBuildRequired
		}
		err = lockTestBuildInput(ctx, tx, *d.testInput)
	} else {
		if d.manifest.OwnerID != owner {
			return ErrVerifiedBuildRequired
		}
		err = lockEmbeddingBuildInput(ctx, tx, version, d.manifest)
	}
	if err != nil {
		return err
	}
	_, err = publishVerifiedBuild(ctx, tx, d.build, 0)
	if errors.Is(err, ErrPublicationRevision) {
		return nil
	}
	return err
}
