package pipeline

import (
	"context"
	"fmt"
	"strconv"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
)

var stageSteps = []core.StepKind{
	core.StepPrepareWorktree,
	core.StepRunAgent,
	core.StepCommit,
	core.StepPush,
	core.StepEnsureDraftPR,
	core.StepPostStatus,
}

type compositeExecutor struct {
	options Options
	factory csfs.Factory
	runID   string
	attempt core.Attempt
	reason  string
}

func (e *compositeExecutor) Run(ctx context.Context, input core.StepInput) (core.StepResult, error) {
	for i, stage := range e.factory.Pipeline.Stages {
		for _, kind := range stageSteps {
			if _, ok := kind.Label(); !ok {
				return core.StepResult{}, fmt.Errorf("pipeline: undeclared step kind %q", kind)
			}
			if kind != core.StepRunAgent {
				continue
			}
			result, err := e.options.Agent.Run(ctx, core.StepInput{
				Kind: core.StepRunAgent, WorkDir: input.WorkDir, Prompt: stage.Prompt,
				RunID: e.runID, StepID: strconv.Itoa(i) + "/" + string(kind), AttemptID: string(e.attempt.ID),
			})
			if err != nil {
				return core.StepResult{}, err
			}
			if result.Status != core.StepSucceeded {
				e.reason = fmt.Sprintf("agent exited with code %d", result.ExitCode)
				return result, nil
			}
		}
	}
	return core.StepResult{Status: core.StepSucceeded}, nil
}
