package summary

import (
	"slices"
	"testing"
)

func TestParseEvidenceAnswerResolvesNumericAndQuotedIDs(t *testing.T) {
	excerpts := []AnswerExcerpt{{ID: 1}, {ID: 2}}
	claims, err := parseEvidenceClaims(`{"answer":"Cobalt blue.","sources":["2",1]}`, "Which color?", excerpts)
	if err != nil || len(claims) != 1 || claims[0].Text != "Cobalt blue." || !slices.Equal(claims[0].Sources, []int{2, 1}) {
		t.Fatalf("parseEvidenceClaims = %v, %v", claims, err)
	}
}

func TestParseEvidenceAnswerRejectsInvalidAndUnavailableIDs(t *testing.T) {
	excerpts := []AnswerExcerpt{{ID: 1}, {ID: 2}}
	for _, ids := range []string{`["3"]`, `[1,"1"]`, `[1.2]`, `["1e0"]`, `["01"]`, `[null]`, `[true]`, `[]`} {
		t.Run(ids, func(t *testing.T) {
			if _, err := parseEvidenceClaims(`{"claims":[{"text":"Cobalt blue.","sources":`+ids+`}]}`, "Which color?", excerpts); err == nil {
				t.Fatalf("accepted invalid sources %s", ids)
			}
		})
	}
}

func TestEvidenceClaimsAllowExplicitRefusalAndKeepSourcesPerClaim(t *testing.T) {
	excerpts := []AnswerExcerpt{{ID: 1}, {ID: 2}}
	question := "Which architecture and package?"
	claims, err := parseEvidenceClaims(`{"claims":[]}`, question, excerpts)
	if err != nil || len(claims) != 0 {
		t.Fatalf("explicit refusal = %v, %v", claims, err)
	}
	claims, err = parseEvidenceClaims(`{"claims":[{"text":"ARM64.","sources":[1]},{"text":"APK.","sources":[2]},
		{"text":"APK.","sources":[2]}]}`, question, excerpts)
	if err != nil || len(claims) != 2 || !slices.Equal(claims[0].Sources, []int{1}) ||
		!slices.Equal(claims[1].Sources, []int{2}) {
		t.Fatalf("claim sources = %v, %v", claims, err)
	}
	for _, raw := range []string{`{"claims":null}`, `{}`,
		`{"claims":[{"text":"Which architecture and package？","sources":[1]}]}`,
		`{"claims":[{"text":"ARM64.","sources":[1]},{"text":"APK.","sources":[3]}]}`} {
		if _, err := parseEvidenceClaims(raw, question, excerpts); err == nil {
			t.Fatalf("accepted invalid claim: %s", raw)
		}
	}
}
