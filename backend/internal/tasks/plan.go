package tasks

import "slices"

type ProcessingPlan struct {
	Revision int            `json:"revision"`
	Stages   []PlannedStage `json:"stages"`
}

type PlannedStage struct {
	Stage     string   `json:"stage"`
	DependsOn []string `json:"depends_on,omitempty"`
	Requires  []string `json:"requires,omitempty"`
}

func PlanIngest(options []string) ProcessingPlan {
	plan := ProcessingPlan{Revision: 1, Stages: []PlannedStage{{Stage: StagePrepare}}}
	wantNote := slices.Contains(options, "illustrated_note")
	for _, stage := range []string{"summary", "key_points", "chapters"} {
		if slices.Contains(options, stage) || (stage == "chapters" && wantNote) {
			// 准备阶段也可能在没有字幕的情况下成功，文字产物另行要求有效文字稿。
			plan.Stages = append(plan.Stages, PlannedStage{
				Stage: stage, DependsOn: []string{StagePrepare}, Requires: []string{"transcript"},
			})
		}
	}
	if slices.Contains(options, "qa_index") {
		plan.Stages = append(plan.Stages,
			PlannedStage{Stage: "build_transcript_index", DependsOn: []string{StagePrepare}, Requires: []string{"transcript"}},
			PlannedStage{Stage: "publish_transcript_index", DependsOn: []string{"build_transcript_index"}},
		)
	}
	if wantNote {
		plan.Stages = append(plan.Stages,
			PlannedStage{Stage: "collect_visual_evidence", DependsOn: []string{"chapters"}, Requires: []string{"video"}},
			PlannedStage{Stage: "illustrated_note", DependsOn: []string{"chapters", "collect_visual_evidence"}},
		)
	}
	return plan
}
