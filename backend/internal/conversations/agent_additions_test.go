package conversations

import (
	"strings"
	"testing"

	"videoassistant/backend/internal/agentservice"
)

func TestAppendConflictClaimsAddsBothSources(t *testing.T) {
	extra := &agentservice.AnswerAdditions{
		SupplementStatus: "completed", Supplement: "base",
		Claims:        []agentservice.AnswerClaim{{Text: "base", Sources: []agentservice.AnswerSource{{Kind: "transcript", ID: "t0"}}}},
		AnswerSources: []agentservice.AnswerSource{{Kind: "transcript", ID: "t0"}},
	}
	report := &agentservice.CollaborationReport{
		Frames: []agentservice.FrameCitation{{FrameObservation: agentservice.FrameObservation{
			FrameID: "f1", AnalysisID: "a1",
		}}},
		Conflicts: []agentservice.EvidenceConflict{
			{SubtitleEvidenceID: "t1", FrameAnalysisID: "a1", SubtitleValue: "20%", VisualValue: "25%"},
			{SubtitleEvidenceID: "t1", FrameAnalysisID: "a1", SubtitleValue: "20%", VisualValue: "25%"},
		},
	}
	appendConflictClaims(extra, report)
	if len(extra.Claims) != 2 || !strings.Contains(extra.Supplement, "20%") || !strings.Contains(extra.Supplement, "25%") {
		t.Fatalf("unexpected conflict additions: %+v", extra)
	}
	if !validAnswerClaims(extra) {
		t.Fatalf("conflict claim should satisfy answer validation: %+v", extra)
	}
	if len(extra.AnswerSources) != 3 {
		t.Fatalf("expected transcript and frame sources, got %+v", extra.AnswerSources)
	}
}
