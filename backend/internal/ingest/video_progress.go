package ingest

import (
	"context"
	"encoding/json"
)

type ProgressEvent struct {
	Sequence uint64
	Type     string
	Payload  json.RawMessage
}

type ProgressPage struct {
	VersionID string
	Sequence  uint64
	Events    []ProgressEvent
}

const ProgressPageSize = 100

func (s *Service) ReadProgress(ctx context.Context, owner, video, version string, after uint64) (ProgressPage, error) {
	var rows []struct {
		VersionID string
		Sequence  uint64
		EventSeq  *uint64
		EventType *string
		Payload   []byte
	}
	// Permission, current version, head, and the page are observed together.
	err := s.repo.db.WithContext(ctx).Raw(`SELECT vv.id AS version_id, COALESCE(h.seq, 0) AS sequence,
		e.seq AS event_seq, e.event_type, e.payload
		FROM videos AS v JOIN `+visibleVersionJoin+`
		JOIN users AS u ON u.id = v.owner_id AND u.status = 'active'
		LEFT JOIN video_progress_heads AS h ON h.version_id = vv.id
		LEFT JOIN video_progress_events AS e ON e.version_id = vv.id AND vv.id = ? AND e.seq > ?
		WHERE v.id = ? AND v.owner_id = ? AND v.deleted_at IS NULL
		ORDER BY e.seq LIMIT ?`, version, after, video, owner, ProgressPageSize).Scan(&rows).Error
	if err != nil {
		return ProgressPage{}, err
	}
	if len(rows) == 0 {
		return ProgressPage{}, ErrNotFound
	}
	first := rows[0]
	if version != "" && version != first.VersionID {
		return ProgressPage{}, ErrVersionChanged
	}
	if after > first.Sequence {
		return ProgressPage{}, InvalidInput("Last-Event-ID points beyond the current progress")
	}
	page := ProgressPage{VersionID: first.VersionID, Sequence: first.Sequence}
	for _, row := range rows {
		if row.EventSeq != nil {
			page.Events = append(page.Events, ProgressEvent{Sequence: *row.EventSeq, Type: *row.EventType, Payload: row.Payload})
		}
	}
	return page, nil
}
