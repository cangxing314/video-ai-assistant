package agentservice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"time"
)

const (
	TextFactRevision       = "text-fact-v1"
	TextFactAnswerRevision = "text-fact-v2"
	CollaborationRevision  = "collaborative-qa-v1"
	EvalSingleRevision     = "evaluation-single-v1"
	EvalFixedRevision      = "evaluation-fixed-v1"
	EvalPlannedRevision    = "evaluation-planned-v1"
)

var ErrInvalidRunResult = errors.New("Agent returned an invalid text fact result")

type TextFactResult struct {
	RunID          string               `json:"run_id"`
	ExecutionEpoch uint64               `json:"execution_epoch"`
	GraphRevision  string               `json:"graph_revision"`
	Status         string               `json:"status"`
	Coverage       TextFactCoverage     `json:"coverage"`
	Evidence       []TranscriptCitation `json:"evidence"`
	Answer         *TextFactAnswer      `json:"answer,omitempty"`
	Collaboration  *CollaborationReport `json:"collaboration,omitempty"`
	Additions      *AnswerAdditions     `json:"additions,omitempty"`
	WebLookup      *bool                `json:"web_lookup,omitempty"`
}

type TextFactCoverage struct {
	ConversationID          string           `json:"conversation_id"`
	InaccessibleMemberCount int              `json:"inaccessible_member_count"`
	Members                 []TextFactMember `json:"members"`
}

type TextFactMember struct {
	VideoID    string  `json:"video_id"`
	VideoTitle string  `json:"video_title"`
	VersionID  *string `json:"version_id"`
	Position   uint64  `json:"position"`
	Status     string  `json:"status"`
	HitCount   int     `json:"hit_count"`
}

type TranscriptCitation struct {
	Kind        string `json:"kind"`
	VideoID     string `json:"video_id"`
	VideoTitle  string `json:"video_title"`
	VersionID   string `json:"version_id"`
	EvidenceID  string `json:"evidence_id"`
	StartMS     *int64 `json:"start_ms"`
	EndMS       *int64 `json:"end_ms"`
	Text        string `json:"text"`
	EvidenceURL string `json:"evidence_url"`
}

func (result TextFactResult) AllTranscriptEvidence() []TranscriptCitation {
	if result.Additions == nil || len(result.Additions.TranscriptContext) == 0 {
		return result.Evidence
	}
	return slices.Concat(result.Evidence, result.Additions.TranscriptContext)
}

type TextFactAnswer struct {
	Kind     string          `json:"kind"`
	Message  string          `json:"message"`
	Excerpts []AnswerExcerpt `json:"excerpts"`
}

type AnswerExcerpt struct {
	SourceType string `json:"source_type"`
	EvidenceID string `json:"evidence_id"`
	Text       string `json:"text"`
}

// ExecuteTextFact invokes the Python graph and validates the response structure and identity.
func (c *Client) ExecuteTextFact(ctx context.Context, handoff RunRequest) (TextFactResult, error) {
	if handoff.ExecutionEpoch == 0 || (handoff.GraphRevision != TextFactRevision && handoff.GraphRevision != TextFactAnswerRevision &&
		!usesObservationReport(handoff.GraphRevision)) {
		return TextFactResult{}, errors.New("text fact execution requires a positive epoch and supported graph revision")
	}
	body, err := c.postRun(ctx, "execute", handoff, 40*time.Second, 64<<20)
	if err != nil {
		return TextFactResult{}, err
	}
	var result TextFactResult
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&result); err != nil || decoder.Decode(new(json.RawMessage)) != io.EOF || !result.matches(handoff) {
		return TextFactResult{}, ErrInvalidRunResult
	}
	return result, nil
}

func (result TextFactResult) matches(handoff RunRequest) bool {
	if result.Additions != nil || (!handoff.WebEnabled && result.WebLookup != nil) {
		return false
	}
	if result.RunID != handoff.RunID || result.ExecutionEpoch != handoff.ExecutionEpoch || result.GraphRevision != handoff.GraphRevision ||
		result.Coverage.ConversationID == "" || result.Coverage.Members == nil || result.Coverage.InaccessibleMemberCount < 0 || result.Evidence == nil {
		return false
	}
	if usesObservationReport(result.GraphRevision) != (result.Collaboration != nil) {
		return false
	}
	hasEvidence := len(result.Evidence) != 0 || result.Collaboration != nil && len(result.Collaboration.Frames) != 0
	if (result.Status != "evidence_found" && result.Status != "insufficient_evidence") ||
		(result.Status == "evidence_found") != hasEvidence {
		return false
	}
	if result.GraphRevision == TextFactRevision {
		return result.Answer == nil
	}
	answer := result.Answer
	if answer == nil || answer.Kind != "extractive" || strings.TrimSpace(answer.Message) == "" ||
		answer.Excerpts == nil || (result.Collaboration == nil && len(answer.Excerpts) != len(result.Evidence)) {
		return false
	}
	cited := make([]TranscriptCitation, 0, len(result.Evidence))
	seen := make(map[string]bool)
	for _, citation := range result.Evidence {
		if result.Collaboration == nil || !seen[citation.VideoID] {
			cited = append(cited, citation)
		}
		seen[citation.VideoID] = true
	}
	if len(cited) != len(answer.Excerpts) {
		return false
	}
	for i, excerpt := range answer.Excerpts {
		citation := cited[i]
		if excerpt.SourceType != "source_grounded" || excerpt.EvidenceID != citation.EvidenceID || excerpt.Text != citation.Text {
			return false
		}
	}
	return true
}

func usesObservationReport(revision string) bool {
	return revision == CollaborationRevision || revision == EvalSingleRevision || revision == EvalFixedRevision ||
		revision == EvalPlannedRevision
}
