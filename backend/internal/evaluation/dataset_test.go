package evaluation

import "testing"

func TestCaseProvenanceAllowsTranscriptDrafts(t *testing.T) {
	item := Case{
		Key: "course-q1", Category: "qa", Split: "development",
		Input:    CaseInput{AssetRef: "course", Instruction: "What was explained?"},
		Expected: Expected{Rubric: "Answer from the referenced caption."},
	}
	for _, value := range []string{"synthetic_fixture", "human_verified", "transcript_derived"} {
		item.Provenance = value
		if err := checkCase(item); err != nil {
			t.Errorf("provenance %q: %v", value, err)
		}
	}
	item.Provenance = "unrecognized"
	if err := checkCase(item); err == nil {
		t.Fatal("unrecognized provenance passed")
	}
}
