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

const publishedTranscriptBuilds = `index_publications AS p
	JOIN index_builds AS b ON b.id = p.build_id AND b.version_id = p.version_id AND b.modality = p.modality`

const eligibleTranscriptBuild = `b.status = 'verified' AND b.execution_epoch = 0
	AND JSON_UNQUOTE(JSON_EXTRACT(b.manifest, '$.owner_id')) = v.owner_id`

const eligiblePublishedTranscript = `p.modality = '` + transcriptModality + `' AND ` + eligibleTranscriptBuild

// PublishedTranscriptExistsSQL checks a trusted version column and the authorized video alias v.
func PublishedTranscriptExistsSQL(versionColumn string) string {
	return "EXISTS (SELECT 1 FROM " + publishedTranscriptBuilds +
		" WHERE p.version_id = " + versionColumn + " AND " + eligiblePublishedTranscript + ")"
}

// PublishedTranscriptLeftJoinSQL attaches the eligible publication as p to an authorized video v.
// The version column is supplied by the caller's SQL.
func PublishedTranscriptLeftJoinSQL(versionColumn string) string {
	return "LEFT JOIN (" + publishedTranscriptBuilds + ") ON p.version_id = " + versionColumn +
		" AND " + eligiblePublishedTranscript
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
	publication, err := publishVerifiedBuild(ctx, tx, build, expectedRevision)
	if err != nil {
		return TranscriptPublication{}, err
	}
	if err := tx.Commit(); err != nil {
		return TranscriptPublication{}, err
	}
	return publication, nil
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
	return publication, nil
}
