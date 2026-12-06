package indexing

import (
	"context"
	"database/sql"
	"errors"

	"gorm.io/gorm"

	"videoassistant/backend/internal/config"
	"videoassistant/backend/internal/embedding"
)

type TranscriptSearchOptions struct {
	MilvusEndpoint string
	Query          string
	Limit          int
	Embedding      *config.EmbeddingConfig
	Hybrid         bool
	EmbedQuery     func(context.Context, *embedding.Client, string) (embedding.Result, error)
}

func (o TranscriptSearchOptions) Validate() error {
	return validateTranscriptSearch(o.Query, o.Limit)
}

type FrozenTranscriptQuery struct {
	build      publishedTranscriptBuild
	candidates transcriptCandidates
}

// SearchFrozenTranscript accepts a publication captured by Go in a trusted scope manifest.
// authorizedVersion must recheck live access and join video and version as v and vv.
func SearchFrozenTranscript(ctx context.Context, db *gorm.DB, owner string, publication TranscriptPublication,
	options TranscriptSearchOptions, authorizedVersion func(*gorm.DB) *gorm.DB,
) (TranscriptSearchResult, error) {
	query, err := QueryFrozenTranscript(ctx, db, owner, publication, options, authorizedVersion)
	if err != nil {
		return TranscriptSearchResult{}, err
	}

	var result TranscriptSearchResult
	err = db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		result, err = query.Resolve(ctx, tx, authorizedVersion)
		return err
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return TranscriptSearchResult{}, err
	}
	return result, nil
}

// QueryFrozenTranscript checks live scope and fetches vector candidates without reading subtitle content.
func QueryFrozenTranscript(ctx context.Context, db *gorm.DB, owner string, publication TranscriptPublication,
	options TranscriptSearchOptions, authorizedVersion func(*gorm.DB) *gorm.DB,
) (FrozenTranscriptQuery, error) {
	if err := options.Validate(); err != nil {
		return FrozenTranscriptQuery{}, err
	}
	if publication.BuildID == "" || publication.VersionID == "" || publication.Revision == 0 || publication.Modality != transcriptModality {
		return FrozenTranscriptQuery{}, ErrNoPublishedTranscript
	}
	build, err := readFrozenTranscriptBuild(authorizedVersion(db.WithContext(ctx)), publication)
	if err != nil {
		return FrozenTranscriptQuery{}, err
	}
	candidates, err := searchTranscriptCandidates(ctx, owner, options, build)
	if err != nil {
		return FrozenTranscriptQuery{}, err
	}
	return FrozenTranscriptQuery{build: build, candidates: candidates}, nil
}

// Resolve rechecks the build and resolves approved candidates using the caller's read snapshot.
func (q FrozenTranscriptQuery) Resolve(ctx context.Context, tx *gorm.DB, authorizedVersion func(*gorm.DB) *gorm.DB) (TranscriptSearchResult, error) {
	current, err := readFrozenTranscriptBuild(authorizedVersion(tx), q.build.TranscriptPublication)
	if err != nil {
		return TranscriptSearchResult{}, err
	}
	if current != q.build {
		return TranscriptSearchResult{}, ErrVerifiedBuildRequired
	}
	return q.candidates.resolve(ctx, tx.Statement.ConnPool, q.build.TranscriptPublication)
}

func readFrozenTranscriptBuild(scope *gorm.DB, publication TranscriptPublication) (publishedTranscriptBuild, error) {
	var row struct {
		CollectionName, Config, ConfigSHA256 string
	}
	err := scope.Select("b.collection_name, b.config, b.config_sha256").
		Joins("JOIN index_builds AS b ON b.id = ? AND b.version_id = vv.id AND b.modality = ?", publication.BuildID, transcriptModality).
		Where("vv.id = ? AND "+eligibleTranscriptBuild, publication.VersionID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return publishedTranscriptBuild{}, ErrNoPublishedTranscript
	}
	if err != nil {
		return publishedTranscriptBuild{}, err
	}
	return publishedTranscriptBuild{
		TranscriptPublication: publication, collection: row.CollectionName, config: row.Config, configHash: row.ConfigSHA256,
	}, nil
}

// ReadFrozenTranscriptEvidence resolves segment IDs from an authorized retained build.
// The caller supplies a version scope bound to the transaction that checks live access.
func ReadFrozenTranscriptEvidence(ctx context.Context, scope *gorm.DB, publication TranscriptPublication, ids []string) (map[string]TranscriptSearchHit, error) {
	if _, err := readFrozenTranscriptBuild(scope, publication); err != nil {
		return nil, err
	}
	return readPublishedSegments(ctx, scope.Statement.ConnPool, publication, ids)
}
