package tasks

import (
	"slices"
	"testing"
)

func TestPlanIngestSelectsOnlyRequiredStages(t *testing.T) {
	for _, tc := range []struct {
		name    string
		options []string
		stages  []string
	}{
		{"summary", []string{"summary"}, []string{StagePrepare, "summary"}},
		{"question answering", []string{"qa_index"}, []string{StagePrepare, "build_transcript_index", "publish_transcript_index"}},
		{"notes add chapters", []string{"illustrated_note"}, []string{StagePrepare, "chapters", "collect_visual_evidence", "illustrated_note"}},
		{"notes reuse chapters", []string{"illustrated_note", "chapters"}, []string{StagePrepare, "chapters", "collect_visual_evidence", "illustrated_note"}},
		{"independent text branches", []string{"qa_index", "key_points", "summary"}, []string{StagePrepare, "summary", "key_points", "build_transcript_index", "publish_transcript_index"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := PlanIngest(tc.options)
			if plan.Revision != 1 || len(plan.Stages) != len(tc.stages) {
				t.Fatalf("unexpected plan %+v", plan)
			}
			for i, stage := range plan.Stages {
				if stage.Stage != tc.stages[i] {
					t.Fatalf("stage %d = %q, want %q", i, stage.Stage, tc.stages[i])
				}
				for _, dependency := range stage.DependsOn {
					if !slices.Contains(tc.stages[:i], dependency) {
						t.Errorf("dependency %q must precede %q", dependency, stage.Stage)
					}
				}
				switch stage.Stage {
				case "summary", "key_points", "chapters", "build_transcript_index":
					if !slices.Equal(stage.DependsOn, []string{StagePrepare}) || !slices.Equal(stage.Requires, []string{"transcript"}) {
						t.Errorf("unexpected transcript prerequisites %+v", stage)
					}
				case "publish_transcript_index":
					if !slices.Equal(stage.DependsOn, []string{"build_transcript_index"}) {
						t.Errorf("index publication must wait for the build: %+v", stage)
					}
				case "collect_visual_evidence":
					if !slices.Equal(stage.DependsOn, []string{"chapters"}) || !slices.Equal(stage.Requires, []string{"video"}) {
						t.Errorf("unexpected visual prerequisites %+v", stage)
					}
				case "illustrated_note":
					if !slices.Equal(stage.DependsOn, []string{"chapters", "collect_visual_evidence"}) {
						t.Errorf("unexpected note prerequisites %+v", stage)
					}
				}
			}
		})
	}
}
