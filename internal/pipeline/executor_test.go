package pipeline

import (
	"context"
	"reflect"
	"testing"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
)

type promptAgent struct{ inputs []core.StepInput }

func (a *promptAgent) Run(_ context.Context, input core.StepInput) (core.StepResult, error) {
	a.inputs = append(a.inputs, input)
	return core.StepResult{Status: core.StepSucceeded}, nil
}

func TestExecutor_ProcessesStagesInOrder(t *testing.T) {
	wantKinds := []core.StepKind{core.StepPrepareWorktree, core.StepRunAgent, core.StepCommit, core.StepPush, core.StepEnsureDraftPR, core.StepPostStatus}
	if !reflect.DeepEqual(stageSteps, wantKinds) {
		t.Fatalf("step order = %v", stageSteps)
	}
	for _, kind := range stageSteps {
		label, ok := kind.Label()
		if !ok || label != core.StepReplaySafe {
			t.Fatalf("undeclared step kind %q", kind)
		}
		if _, ok := core.StepLabels[kind]; !ok {
			t.Fatalf("step kind %q absent from labels", kind)
		}
	}
	agent := &promptAgent{}
	e := &compositeExecutor{options: Options{Agent: agent, Worktrees: &worktreeSpy{}}, factory: csfs.Factory{Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Prompt: "first"}, {Prompt: "second"}}}}, runID: "run1", attempt: core.Attempt{ID: "attempt1"}}
	result, err := e.Run(context.Background(), core.StepInput{WorkDir: t.TempDir()})
	if err != nil || result.Status != core.StepSucceeded {
		t.Fatalf("result = %+v, %v", result, err)
	}
	if len(agent.inputs) != 2 {
		t.Fatalf("agent calls = %d", len(agent.inputs))
	}
	for i, want := range []string{"first", "second"} {
		input := agent.inputs[i]
		if input.Prompt != want || input.StepID != string(rune('0'+i))+"/run_agent" || input.RunID != "run1" || input.AttemptID != "attempt1" || input.Kind != core.StepRunAgent || len(input.Args) != 0 {
			t.Fatalf("input %d = %+v", i, input)
		}
	}
}
