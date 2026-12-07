package summary

import (
	"strings"
	"testing"
)

func TestParsePlan(t *testing.T) {
	plan, err := parsePlan(`{"use_visual": true, "rewrite_query": "BST rule", "follow_up": false}`, true)
	if err != nil || !plan.UseVisual || plan.RewriteQuery == nil || *plan.RewriteQuery != "BST rule" || plan.FollowUp {
		t.Fatalf("unexpected plan: %+v err=%v", plan, err)
	}
}

func TestParsePlanForcesVisualOff(t *testing.T) {
	plan, err := parsePlan("```json\n{\"use_visual\": true, \"rewrite_query\": null, \"follow_up\": true}\n```", false)
	if err != nil || plan.UseVisual || plan.RewriteQuery != nil || !plan.FollowUp {
		t.Fatalf("unexpected plan: %+v err=%v", plan, err)
	}
}

func TestParsePlanRejectsMissingBooleans(t *testing.T) {
	plan, err := parsePlan(`{"use_visual": true, "follow_up": false}`, true)
	if err != nil || !plan.UseVisual || plan.RewriteQuery != nil {
		t.Fatalf("missing rewrite_query should mean null: %+v err=%v", plan, err)
	}
	for _, raw := range []string{
		`{"use_visual": true, "rewrite_query": null}`,
		`{"rewrite_query": null, "follow_up": false}`,
		`not json`,
	} {
		if _, err := parsePlan(raw, true); err == nil {
			t.Fatalf("expected error for %q", raw)
		}
	}
}

func TestParsePlanRejectsLongRewrite(t *testing.T) {
	raw := `{"use_visual": false, "rewrite_query": "` + strings.Repeat("x", 201) + `", "follow_up": false}`
	if _, err := parsePlan(raw, true); err == nil {
		t.Fatal("expected long rewrite_query to fail")
	}
}

func TestNarrationQuestionForcesVisualOff(t *testing.T) {
	plan := forceNarrationPlan(Plan{UseVisual: true}, "What conversion rate does the narration say?")
	if plan.UseVisual {
		t.Fatal("narration-only questions must not fetch a frame")
	}
	if !forceNarrationPlan(Plan{UseVisual: true}, "What is the left child of 50?").UseVisual {
		t.Fatal("a diagram question should keep visual on")
	}
}
