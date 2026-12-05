package ingest

import (
	"testing"

	"videoassistant/backend/internal/tasks"
)

func TestSelectedOutputsExplainUnavailableTranscript(t *testing.T) {
	plan := tasks.PlanIngest([]string{"summary", "illustrated_note", "qa_index"})
	video := Video{ProcessingPlan: &plan}
	view := videoView{HasPlayback: true}
	for _, reason := range []string{"asr_not_configured", "no_audio_track", "no_speech", "no_subtitle"} {
		video.Transcript = &TranscriptSummary{Status: "unavailable", Reason: reason}
		states := view.productStates(video, nil, false, false, false)
		for _, name := range []string{"chapters", "summary", "qa_index", "visual_evidence", "illustrated_note"} {
			state := states[name]
			if state.Status != "unavailable" || state.Reason != "transcript_required" || state.DependencyReason != reason {
				t.Errorf("%s after %s: got %+v", name, reason, state)
			}
		}
		if state := states["key_points"]; state.Status != "not_selected" || state.DependencyReason != "" {
			t.Errorf("unexpected unselected state: %+v", state)
		}
	}
	video.Transcript = &TranscriptSummary{Status: "pending"}
	if state := view.productStates(video, nil, false, false, false)["chapters"]; state.Status != "waiting" || state.DependencyReason != "" {
		t.Errorf("unexpected pending state: %+v", state)
	}
}
