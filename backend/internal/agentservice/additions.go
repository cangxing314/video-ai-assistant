package agentservice

import "time"

const SupplementInsufficientEvidence = "insufficient_evidence"

type AnswerAdditions struct {
	WebStatus         string               `json:"web_status"`
	WebSources        []WebSource          `json:"web_grounded,omitempty"`
	SupplementStatus  string               `json:"supplement_status"`
	Supplement        string               `json:"supplementary_explanation,omitempty"`
	AnswerSources     []AnswerSource       `json:"answer_sources,omitempty"`
	Claims            []AnswerClaim        `json:"claims,omitempty"`
	TranscriptContext []TranscriptCitation `json:"transcript_context,omitempty"`
}

type AnswerClaim struct {
	Text    string         `json:"text"`
	Sources []AnswerSource `json:"sources"`
}

type AnswerSource struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type WebSource struct {
	Kind      string    `json:"kind" gorm:"-"`
	RunID     string    `json:"run_id"`
	SourceID  string    `json:"source_id" gorm:"column:id"`
	URL       string    `json:"url"`
	Title     string    `json:"title"`
	Excerpt   string    `json:"excerpt"`
	FetchedAt time.Time `json:"fetched_at"`
}

func (a AnswerAdditions) Incomplete() bool {
	return a.WebStatus == "failed" || a.WebStatus == "unavailable" || a.WebStatus == "no_results" ||
		a.WebStatus == "partial" || a.SupplementStatus == "failed" || a.SupplementStatus == "quota_limited"
}
