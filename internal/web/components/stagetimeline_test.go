package components

import (
	"strings"
	"testing"
)

func TestStageTimeline_RendersEachStage(t *testing.T) {
	stages := []Stage{
		{Name: "Plan", State: "succeeded"},
		{Name: "Build", State: "running"},
		{Name: "Deploy", State: "queued"},
	}

	got := render(t, StageTimeline(StageTimelineProps{Stages: stages}))

	if !strings.Contains(got, `<ol class="stage-timeline">`) {
		t.Fatalf("StageTimeline: missing <ol class=\"stage-timeline\">, got: %s", got)
	}
	if n := strings.Count(got, "<li>"); n != len(stages) {
		t.Errorf("StageTimeline: got %d <li> elements, want %d, got: %s", n, len(stages), got)
	}
	for _, s := range stages {
		if !strings.Contains(got, s.Name) {
			t.Errorf("StageTimeline: missing stage name %q, got: %s", s.Name, got)
		}
		if !strings.Contains(got, `data-state="`+s.State+`"`) {
			t.Errorf("StageTimeline: missing StatusBadge for state %q, got: %s", s.State, got)
		}
	}
}
