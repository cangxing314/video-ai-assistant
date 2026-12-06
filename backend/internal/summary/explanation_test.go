package summary

import (
	"slices"
	"testing"
)

func TestParseEvidenceAnswerResolvesNumericAndQuotedIDs(t *testing.T) {
	excerpts := []AnswerExcerpt{{ID: 1}, {ID: 2}}
	answer, ids, err := parseEvidenceAnswer(`{"answer":"Cobalt blue.","sources":["2",1]}`, excerpts)
	if err != nil || answer != "Cobalt blue." || !slices.Equal(ids, []int{2, 1}) {
		t.Fatalf("parseEvidenceAnswer = %q, %v, %v", answer, ids, err)
	}
}

func TestParseEvidenceAnswerRejectsInvalidAndUnavailableIDs(t *testing.T) {
	excerpts := []AnswerExcerpt{{ID: 1}, {ID: 2}}
	for _, ids := range []string{`["3"]`, `[1,"1"]`, `[1.2]`, `["1e0"]`, `["01"]`, `[null]`, `[true]`, `[]`} {
		t.Run(ids, func(t *testing.T) {
			if _, _, err := parseEvidenceAnswer(`{"answer":"Cobalt blue.","sources":`+ids+`}`, excerpts); err == nil {
				t.Fatalf("accepted invalid sources %s", ids)
			}
		})
	}
}
