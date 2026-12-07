package summary

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"videoassistant/backend/internal/modelquota"
)

const planInstructions = `You coordinate a video question-answering run. Decide only whether a saved video frame is needed.
Return one JSON object: {"use_visual": bool, "rewrite_query": string|null, "follow_up": bool}.
Rules:
- use_visual=true only when the answer is a value, label, node, arrow, colour, layout, code, or spatial relation that is shown on screen. A question with a specific value or timestamp about a diagram normally needs a frame, even without the word "frame".
- use_visual=false for definitions, rules, complexity, or conceptual explanations that can be answered from speech. Do not fetch a frame just because the question names a data structure.
- rewrite_query only for pronouns/vague references; otherwise null.
- follow_up=true only if one extra retrieval could fill a gap.
Examples:
Q: What is the left child of 50? -> {"use_visual": true, "rewrite_query": null, "follow_up": false}
Q: What is the BST ordering rule? -> {"use_visual": false, "rewrite_query": null, "follow_up": false}
Q: What is the time complexity of red-black insertion? -> {"use_visual": false, "rewrite_query": null, "follow_up": false}
Q: What is a leaf? -> {"use_visual": false, "rewrite_query": null, "follow_up": false}`

type Plan struct {
	UseVisual    bool    `json:"use_visual"`
	RewriteQuery *string `json:"rewrite_query"`
	FollowUp     bool    `json:"follow_up"`
	Degraded     bool    `json:"degraded,omitempty"`
}

var narrationOnly = regexp.MustCompile(`(?i)\b(?:narration|narrator|speaker|transcript|verbatim|says|said)\b|原话|字幕|口播|旁白`)

func forceNarrationPlan(plan Plan, question string) Plan {
	if narrationOnly.MatchString(question) {
		plan.UseVisual = false
	}
	return plan
}

func (client *Client) Plan(ctx context.Context, question string, visualEnabled bool, meter *modelquota.Meter) (Plan, error) {
	input, err := json.Marshal(struct {
		Question      string `json:"question"`
		VisualEnabled bool   `json:"visual_enabled"`
	}{question, visualEnabled})
	if err != nil {
		return Plan{}, err
	}
	zero := 0.0
	options := &responseOptions{Temperature: &zero}
	if client.groundedNoThink {
		options.ReasoningEffort = "none"
	}
	raw, err := client.measuredCompletion(ctx, planInstructions, string(input), 200, meter, 8*time.Second, options)
	if err != nil {
		return Plan{}, err
	}
	plan, err := parsePlan(raw, visualEnabled)
	if err != nil {
		// A malformed plan must not fail the run: the agent falls back to its
		// deterministic routing rule, and the caller can see that it degraded.
		return Plan{FollowUp: true, Degraded: true}, nil
	}
	return forceNarrationPlan(plan, question), nil
}

func parsePlan(raw string, visualEnabled bool) (Plan, error) {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "```") {
		raw = strings.TrimPrefix(raw, "```json")
		raw = strings.TrimPrefix(raw, "```")
		raw = strings.TrimSuffix(raw, "```")
	}
	start, end := strings.Index(raw, "{"), strings.LastIndex(raw, "}")
	if start < 0 || end <= start {
		return Plan{}, errors.New("model plan was not a JSON object")
	}
	var body struct {
		UseVisual    *bool   `json:"use_visual"`
		RewriteQuery *string `json:"rewrite_query"`
		FollowUp     *bool   `json:"follow_up"`
	}
	if err := json.Unmarshal([]byte(raw[start:end+1]), &body); err != nil {
		return Plan{}, errors.New("model plan was not valid JSON")
	}
	if body.UseVisual == nil || body.FollowUp == nil {
		return Plan{}, errors.New("model plan omitted a required boolean")
	}
	plan := Plan{UseVisual: visualEnabled && *body.UseVisual, FollowUp: *body.FollowUp}
	if body.RewriteQuery != nil {
		query := strings.TrimSpace(*body.RewriteQuery)
		if query != "" {
			if utf8.RuneCountInString(query) > 200 {
				return Plan{}, errors.New("model plan rewrite_query was too long")
			}
			plan.RewriteQuery = &query
		}
	}
	return plan, nil
}
