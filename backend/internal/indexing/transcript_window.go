package indexing

import (
	"context"

	"gorm.io/gorm"
)

const TranscriptContextRevision = "adjacent-transcript-v1"

const (
	windowSide     = 3
	windowMaxGapMS = 1000
	windowRadiusMS = 10000
)

type transcriptWindowRow struct {
	TranscriptSearchHit
	ordinal int64
}

// ReadFrozenTranscriptWindow returns nearby cues from the same authorized build.
// The version scope must be checked in the caller's authorization snapshot.
func ReadFrozenTranscriptWindow(ctx context.Context, scope *gorm.DB, publication TranscriptPublication, anchor string) ([]TranscriptSearchHit, error) {
	if _, err := readFrozenTranscriptBuild(scope, publication); err != nil {
		return nil, err
	}
	rows, err := scope.Statement.ConnPool.QueryContext(ctx, `SELECT s.id, s.start_ms, s.end_ms, s.content, s.ordinal
		FROM segments a
		JOIN index_builds b ON b.id = ? AND b.version_id = a.version_id AND b.modality = a.modality
		JOIN segments s ON s.version_id = a.version_id AND s.modality = a.modality
			AND s.ordinal BETWEEN GREATEST(CAST(a.ordinal AS SIGNED) - ?, 0) AND a.ordinal + ?
		WHERE a.id = ? AND a.version_id = ? AND a.modality = ?
			AND JSON_CONTAINS(b.manifest, JSON_QUOTE(a.id), '$.segment_ids')
			AND JSON_CONTAINS(b.manifest, JSON_QUOTE(s.id), '$.segment_ids')
		ORDER BY s.ordinal LIMIT ?`, publication.BuildID, windowSide, windowSide, anchor, publication.VersionID,
		publication.Modality, 2*windowSide+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	neighbors := make([]transcriptWindowRow, 0, 2*windowSide+1)
	for rows.Next() {
		var row transcriptWindowRow
		if err := rows.Scan(&row.SegmentID, &row.StartMS, &row.EndMS, &row.Content, &row.ordinal); err != nil {
			return nil, err
		}
		neighbors = append(neighbors, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return continuousTranscriptWindow(neighbors, anchor), nil
}

func continuousTranscriptWindow(rows []transcriptWindowRow, anchor string) []TranscriptSearchHit {
	for center, row := range rows {
		if row.SegmentID != anchor {
			continue
		}
		first, last := center, center
		for first > 0 {
			before, next := rows[first-1], rows[first]
			if before.ordinal+1 != next.ordinal || next.StartMS-before.EndMS > windowMaxGapMS ||
				before.EndMS <= row.StartMS-windowRadiusMS {
				break
			}
			first--
		}
		for last+1 < len(rows) {
			before, next := rows[last], rows[last+1]
			if before.ordinal+1 != next.ordinal || next.StartMS-before.EndMS > windowMaxGapMS ||
				next.StartMS >= row.EndMS+windowRadiusMS {
				break
			}
			last++
		}
		result := make([]TranscriptSearchHit, 0, last-first+1)
		for _, item := range rows[first : last+1] {
			result = append(result, item.TranscriptSearchHit)
		}
		return result
	}
	return nil
}
