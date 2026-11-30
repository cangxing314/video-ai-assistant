package indexing

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

var (
	ErrVerifiedBuildRequired = errors.New("build must have a matching verified record")
	ErrPublicationRevision   = errors.New("index publication revision changed")
)

type TranscriptPublication struct {
	VersionID string `json:"version_id"`
	Modality  string `json:"modality"`
	BuildID   string `json:"build_id"`
	Revision  uint64 `json:"revision"`
}

func PublishTranscriptTestBuild(ctx context.Context, db *sql.DB, endpoint, buildID string, input TranscriptInput, expectedRevision uint64) (TranscriptPublication, error) {
	verification, err := VerifyTranscriptTestBuild(ctx, endpoint, buildID, input)
	if err != nil {
		return TranscriptPublication{}, err
	}
	build, err := describeVerifiedTestBuild(input, verification)
	if err != nil {
		return TranscriptPublication{}, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return TranscriptPublication{}, err
	}
	defer tx.Rollback()
	if err := lockTestBuildInput(ctx, tx, input); err != nil {
		return TranscriptPublication{}, err
	}
	return publishVerifiedBuild(ctx, tx, build, expectedRevision)
}

func publishVerifiedBuild(ctx context.Context, tx *sql.Tx, build verifiedTranscriptBuild, expectedRevision uint64) (TranscriptPublication, error) {
	match, err := build.lockMatchingRow(ctx, tx)
	if err != nil {
		return TranscriptPublication{}, err
	}
	if !match {
		return TranscriptPublication{}, ErrVerifiedBuildRequired
	}

	publication := TranscriptPublication{VersionID: build.versionID, Modality: build.modality}
	err = tx.QueryRowContext(ctx, `SELECT build_id, revision FROM index_publications
		WHERE version_id = ? AND modality = ? FOR UPDATE`, build.versionID, build.modality).
		Scan(&publication.BuildID, &publication.Revision)
	firstPublication := errors.Is(err, sql.ErrNoRows)
	if err != nil && !firstPublication {
		return TranscriptPublication{}, err
	}
	if publication.BuildID != build.id {
		if publication.Revision != expectedRevision {
			return TranscriptPublication{}, fmt.Errorf("%w: expected %d, current %d", ErrPublicationRevision, expectedRevision, publication.Revision)
		}
		if firstPublication {
			_, err = tx.ExecContext(ctx, `INSERT INTO index_publications (version_id, modality, build_id, revision)
				VALUES (?, ?, ?, 1)`, build.versionID, build.modality, build.id)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE index_publications SET build_id = ?, revision = revision + 1
				WHERE version_id = ? AND modality = ?`, build.id, build.versionID, build.modality)
		}
		if err != nil {
			return TranscriptPublication{}, err
		}
		publication.BuildID = build.id
		publication.Revision++
	}
	if err := tx.Commit(); err != nil {
		return TranscriptPublication{}, err
	}
	return publication, nil
}
