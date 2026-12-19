package core

import "testing"

func TestStepLabels_EveryDeclaredKindHasALabel(t *testing.T) {
	mvpKinds := []StepKind{
		StepPrepareWorktree,
		StepRunAgent,
		StepCommit,
		StepPush,
		StepEnsureDraftPR,
		StepPostStatus,
	}

	for _, k := range mvpKinds {
		label, ok := k.Label()
		if !ok {
			t.Errorf("StepKind(%q).Label() reported not declared", k)
			continue
		}
		if label != StepReplaySafe {
			t.Errorf("StepKind(%q).Label() = %q, want %q", k, label, StepReplaySafe)
		}
	}
}

func TestStepKind_Label_UndeclaredKind(t *testing.T) {
	_, ok := StepKind("not_a_real_kind").Label()
	if ok {
		t.Errorf("Label() reported an undeclared StepKind as declared")
	}
}
