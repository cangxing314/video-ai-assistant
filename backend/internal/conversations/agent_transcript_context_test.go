package conversations

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"videoassistant/backend/internal/agentservice"
)

func TestTranscriptPromptOrderKeepsRankedHitsAndDeduplicatesWindows(t *testing.T) {
	cue := func(id string) agentservice.TranscriptCitation {
		return agentservice.TranscriptCitation{EvidenceID: id, Text: id}
	}
	anchors := []agentservice.TranscriptCitation{cue("anchor"), cue("second"), cue("outside")}
	windows := [][]agentservice.TranscriptCitation{
		{cue("before"), cue("anchor"), cue("shared")},
		{cue("shared"), cue("second"), cue("after")},
	}
	ordered, extra := transcriptPromptOrder(anchors, windows)
	ids := func(cues []agentservice.TranscriptCitation) []string {
		var out []string
		for _, c := range cues {
			out = append(out, c.EvidenceID)
		}
		return out
	}
	if !slices.Equal(ids(ordered), []string{"before", "anchor", "shared", "second", "after", "outside"}) ||
		!slices.Equal(ids(extra), []string{"before", "shared", "after"}) {
		t.Fatalf("prompt = %v; added = %v", ids(ordered), ids(extra))
	}
}

func TestTranscriptPromptOrderDoesNotDropAnAnchorAtContextBudget(t *testing.T) {
	anchor := agentservice.TranscriptCitation{EvidenceID: "anchor", Text: "keep me"}
	var window []agentservice.TranscriptCitation
	for i := range 10 {
		window = append(window, agentservice.TranscriptCitation{EvidenceID: fmt.Sprint(i), Text: strings.Repeat("字", 601)})
	}
	ordered, extra := transcriptPromptOrder([]agentservice.TranscriptCitation{anchor}, [][]agentservice.TranscriptCitation{window})
	if len(extra) != 3 || len(ordered) != 4 || ordered[3].EvidenceID != anchor.EvidenceID {
		t.Fatalf("budget removed an anchor or added too much context: %+v", ordered)
	}
}
