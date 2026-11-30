package transcript

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

const Modality = "transcript"

var ErrNoTranscript = errors.New("no transcript segments for this owner and version")

type Reader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type Segment struct {
	ID, Text       string
	Ordinal        uint32
	StartMS, EndMS int64
}

func Digest(segments []Segment) (string, error) {
	data, err := json.Marshal(segments)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(data)), nil
}

func ReadSegments(ctx context.Context, db Reader, ownerID, versionID string) ([]Segment, error) {
	return readSegments(ctx, db, ownerID, versionID, "")
}

// LockSegments requires an active transaction so the locks cover the caller's write.
func LockSegments(ctx context.Context, tx Reader, ownerID, versionID string) ([]Segment, error) {
	return readSegments(ctx, tx, ownerID, versionID, " FOR UPDATE")
}

func readSegments(ctx context.Context, db Reader, ownerID, versionID, lockClause string) ([]Segment, error) {
	rows, err := db.QueryContext(ctx, `SELECT s.id, s.ordinal, s.content, s.start_ms, s.end_ms
		FROM segments s
		JOIN video_versions vv ON vv.id = s.version_id
		JOIN videos v ON v.id = vv.video_id
		JOIN users u ON u.id = v.owner_id AND u.status = 'active'
		WHERE s.version_id = ? AND v.owner_id = ? AND v.deleted_at IS NULL AND s.modality = ?
		ORDER BY s.ordinal`+lockClause, versionID, ownerID, Modality)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var segments []Segment
	for rows.Next() {
		var segment Segment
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
