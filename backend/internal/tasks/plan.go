package tasks

import (
	"encoding/json"
	"slices"
)

type ProcessingPlan struct {
	Revision int            `json:"revision"`
	Stages   []PlannedStage `json:"stages"`
}

type PlannedStage struct {
	Stage     string   `json:"stage"`
	DependsOn []string `json:"depends_on,omitempty"`
	Requires  []string `json:"requires,omitempty"`
}

func ReadPlan(configJSON, additionsJSON []byte) (*ProcessingPlan, error) {
	var config struct {
		Options []string        `json:"processing_options"`
		Plan    *ProcessingPlan `json:"processing_plan"`
	}
	if len(configJSON) > 0 {
		if err := json.Unmarshal(configJSON, &config); err != nil {
			return nil, err
		}
	}
	var additions []string
	if len(additionsJSON) > 0 {
		if err := json.Unmarshal(additionsJSON, &additions); err != nil {
			return nil, err
		}
	}
	if len(additions) == 0 && (config.Plan != nil || len(config.Options) == 0) {
		return config.Plan, nil
	}
	plan := PlanIngest(append(config.Options, additions...))
	return &plan, nil
}

func hasStage(plan *ProcessingPlan, name string) bool {
	return plan != nil && slices.ContainsFunc(plan.Stages, func(stage PlannedStage) bool { return stage.Stage == name })
}

func PlanIngest(options []string) ProcessingPlan {
	plan := ProcessingPlan{Revision: 1, Stages: []PlannedStage{{Stage: StagePrepare}}}
	wantImages := slices.Contains(options, "illustrated_note")
	wantNote := wantImages || slices.Contains(options, "text_note")
	for _, stage := range []string{StageSummary, "key_points", StageChapters} {
		if slices.Contains(options, stage) || (stage == StageChapters && wantNote) {
			// 准备阶段也可能在没有字幕的情况下成功，文字产物另行要求有效文字稿。
			plan.Stages = append(plan.Stages, PlannedStage{
				Stage: stage, DependsOn: []string{StagePrepare}, Requires: []string{"transcript"},
			})
		}
	}
	if slices.Contains(options, "qa_index") {
		plan.Stages = append(plan.Stages,
			PlannedStage{Stage: StageIndexBuild, DependsOn: []string{StagePrepare}, Requires: []string{"transcript"}},
			PlannedStage{Stage: StageIndexPublish, DependsOn: []string{StageIndexBuild}},
		)
	}
	if wantNote {
		dependencies := []string{StageChapters}
		if wantImages {
			plan.Stages = append(plan.Stages, PlannedStage{Stage: StageVisualEvidence, DependsOn: []string{StageChapters}, Requires: []string{"video"}})
			dependencies = append(dependencies, StageVisualEvidence)
		}
		plan.Stages = append(plan.Stages, PlannedStage{Stage: StageIllustratedNote, DependsOn: dependencies})
	}
	return plan
}
