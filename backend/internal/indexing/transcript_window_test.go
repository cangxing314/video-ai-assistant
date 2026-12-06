package indexing

import (
	"slices"
	"testing"
)

func TestContinuousTranscriptWindowStopsAtGapsAndMissingOrdinals(t *testing.T) {
	row := func(id string, ordinal, start, end int64) transcriptWindowRow {
		return transcriptWindowRow{TranscriptSearchHit: TranscriptSearchHit{SegmentID: id, StartMS: start, EndMS: end}, ordinal: ordinal}
	}
	rows := []transcriptWindowRow{
		row("past-pause", 1, 1000, 2000),
		row("previous", 2, 4500, 5200),
		row("anchor", 3, 5350, 5700),
		row("next", 4, 6100, 6300),
		row("skipped", 6, 6400, 6600),
	}
	var ids []string
	for _, hit := range continuousTranscriptWindow(rows, "anchor") {
		ids = append(ids, hit.SegmentID)
	}
	if !slices.Equal(ids, []string{"previous", "anchor", "next"}) {
		t.Fatalf("window = %v", ids)
	}
	if hits := continuousTranscriptWindow(rows, "unpublished"); len(hits) != 0 {
		t.Fatalf("unpublished anchor returned %+v", hits)
	}
}
