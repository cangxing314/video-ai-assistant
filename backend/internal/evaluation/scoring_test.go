package evaluation

import (
	"testing"

	"videoassistant/backend/internal/agentservice"
	"videoassistant/backend/internal/conversations"
)

func TestDiagnosticsCountWindowsWithoutTreatingKeywordsAsCorrectness(t *testing.T) {
	start, end := int64(1000), int64(2500)
	run := &agentservice.TextFactResult{
		Status: "evidence_found",
		Answer: &agentservice.TextFactAnswer{Message: "unverified fabricated conclusion",
			Excerpts: []agentservice.AnswerExcerpt{{Text: "genuine caption"}}},
		Evidence: []agentservice.TranscriptCitation{{StartMS: &start, EndMS: &end}},
		Collaboration: &agentservice.CollaborationReport{Frames: []agentservice.FrameCitation{{
			FrameObservation: agentservice.FrameObservation{TimestampUS: 3500500, Text: "frame observation"},
		}}},
	}
	got := diagnostics(Expected{MustAbstain: true, Keywords: []string{"genuine", "observation", "missing"}, ReferenceRanges: []Range{
		{StartMS: 900, EndMS: 1000}, {StartMS: 1000, EndMS: 1200}, {StartMS: 3500, EndMS: 3600},
	}}, run)
	if got.ReferenceCoverage == nil || *got.ReferenceCoverage != 2.0/3 || got.KeywordMatches != 2 || got.Abstained ||
		!got.ExpectedAbstain || got.FrameCount != 1 {
		t.Fatalf("unexpected diagnostic: %+v", got)
	}
	latency := int64(75)
	usage := map[string]conversations.AgentUsage{"actual": {Calls: 1, Tokens: 10}, "unknown": {Calls: 1, Tokens: 20}}
	metrics := summarize([]CaseResult{
		{Status: "succeeded", Diagnostics: got, ExecutionMS: &latency, Usage: usage},
		{Status: "timed_out"}, {Status: "failed"}, {Status: "cancelled"},
	})
	if metrics.Total != 4 || metrics.Reviewed != 0 || metrics.CoverageScored != 1 || metrics.ModelCalls != 2 ||
		metrics.ActualTokens != 10 || metrics.UnknownTokens != 20 || metrics.ExecutionP95MS == nil || *metrics.ExecutionP95MS != latency {
		t.Fatalf("denominator or usage difference lost: %+v", metrics)
	}
	run.Additions = &agentservice.AnswerAdditions{SupplementStatus: agentservice.SupplementInsufficientEvidence}
	if got := diagnostics(Expected{MustAbstain: true}, run); !got.Abstained || !got.ExpectedAbstain {
		t.Fatalf("explicit refusal with retrieved excerpts was not recognized: %+v", got)
	}
}
