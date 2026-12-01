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

func ReadPage(ctx context.Context, db Reader, ownerID, versionID, keyword string, firstOrdinal uint32, limit int) ([]Segment, error) {
	filter := ` AND s.ordinal >= ?`
	args := []any{firstOrdinal}
	if keyword != "" {
		// LOCATE 按子串查找，百分号和下划线就是正文里的字符。
		filter += ` AND LOCATE(CONVERT(? USING utf8mb4) COLLATE utf8mb4_0900_as_ci,
			CONVERT(s.content USING utf8mb4) COLLATE utf8mb4_0900_as_ci) > 0`
		args = append(args, keyword)
	}
	return querySegments(ctx, db, ownerID, versionID, filter+` ORDER BY s.ordinal LIMIT ?`, append(args, limit)...)
}

func readSegments(ctx context.Context, db Reader, ownerID, versionID, lockClause string) ([]Segment, error) {
	segments, err := querySegments(ctx, db, ownerID, versionID, ` ORDER BY s.ordinal`+lockClause)
	if err == nil && len(segments) == 0 {
		return nil, ErrNoTranscript
	}
	return segments, err
}

func querySegments(ctx context.Context, db Reader, ownerID, versionID, suffix string, pageArgs ...any) ([]Segment, error) {
	args := append([]any{versionID, ownerID, Modality}, pageArgs...)
	rows, err := db.QueryContext(ctx, `SELECT s.id, s.ordinal, s.content, s.start_ms, s.end_ms
		FROM segments s
		JOIN video_versions vv ON vv.id = s.version_id
		JOIN videos v ON v.id = vv.video_id
		JOIN users u ON u.id = v.owner_id AND u.status = 'active'
		WHERE s.version_id = ? AND v.owner_id = ? AND v.deleted_at IS NULL AND s.modality = ?`+suffix, args...)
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
	return segments, nil
}
