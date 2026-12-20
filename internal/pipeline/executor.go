package pipeline

import (
	"context"
	"fmt"
	"strconv"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/worktree"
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
		committed, err := stageCommitted(ctx, input.WorkDir, string(e.attempt.ID), i)
		if err != nil {
			return core.StepResult{}, err
		}
		for _, kind := range stageSteps {
			if _, ok := kind.Label(); !ok {
				return core.StepResult{}, fmt.Errorf("pipeline: undeclared step kind %q", kind)
			}
			switch kind {
			case core.StepPrepareWorktree:
				status, err := e.options.Worktrees.Status(ctx, e.runID)
				if err != nil {
					return core.StepResult{}, err
				}
				if status.Status == worktree.StatusMissing {
					return e.fail("worktree is missing"), nil
				}
				if i == 0 && !committed {
					if err := e.options.Worktrees.Reset(ctx, e.runID); err != nil {
						return core.StepResult{}, err
					}
				}
			case core.StepRunAgent:
				if committed {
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
				status, err := e.options.Worktrees.Status(ctx, e.runID)
				if err != nil {
					return core.StepResult{}, err
				}
				if status.Status == worktree.StatusClean {
					return e.fail("agent produced no changes"), nil
				}
			case core.StepCommit:
				if committed {
					continue
				}
				if err := commitStage(ctx, input.WorkDir, string(e.attempt.ID), i, stage.Name); err != nil {
					return core.StepResult{}, err
				}
			}
		}
	}
	return core.StepResult{Status: core.StepSucceeded}, nil
}

func (e *compositeExecutor) fail(reason string) core.StepResult {
	e.reason = reason
	return core.StepResult{Status: core.StepFailed}
}
