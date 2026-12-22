package pipeline

import (
	"context"
	"fmt"
	"os"
	"strconv"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/procs"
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

// Run isolates every path, identity and GitHub call it makes to input's
// own RunID/AttemptID whenever the caller supplies them, never falling
// back to e.runID/e.attempt -- the fields a Pipeline.Run or
// reconcileManagedEngine caller set only when constructing this
// executor -- except for a caller that leaves input's own RunID or
// AttemptID empty (e.g. an existing direct unit test exercising Run in
// isolation), which keeps today's construction-time identity unchanged.
// A single Engine's Launch replays every pending workflow sharing its
// onrise.db, not only the one attempt this executor was built for
// (recovery.go's reconcileManagedEngine shares one Engine, and so one
// compositeExecutor, across whichever attempts Launch resumes);
// engine.runStep always passes the actually-executing attempt's own
// RunID/AttemptID in input, so preferring it here, on every call, is
// what keeps a replayed attempt's own files, identity records, branch
// and PR comments from ever landing under a different attempt's or
// run's paths.
func (e *compositeExecutor) Run(ctx context.Context, input core.StepInput) (core.StepResult, error) {
	runID, attemptID := input.RunID, input.AttemptID
	if runID == "" {
		runID = e.runID
	}
	if attemptID == "" {
		attemptID = string(e.attempt.ID)
	}
	for i, stage := range e.factory.Pipeline.Stages {
		committed, err := stageCommitted(ctx, input.WorkDir, attemptID, i)
		if err != nil {
			return core.StepResult{}, err
		}
		for _, kind := range stageSteps {
			label := e.options.StepLabel
			if label == nil {
				label = core.StepKind.Label
			}
			if value, ok := label(kind); !ok || (value != core.StepReplaySafe && value != core.StepRequiresHuman) {
				return core.StepResult{}, fmt.Errorf("pipeline: undeclared step kind %q", kind)
			}
			stepID := strconv.Itoa(i) + "/" + string(kind)
			if e.options.Home != "" {
				if err := writeStep(e.options.Home, runID, attemptID, interruptedStep{Stage: stage.Name, Kind: kind, StepID: stepID, Status: stepInProgress}); err != nil {
					return core.StepResult{}, err
				}
			}
			switch kind {
			case core.StepPrepareWorktree:
				status, err := e.options.Worktrees.Status(ctx, runID)
				if err != nil {
					return core.StepResult{}, err
				}
				if status.Status == worktree.StatusMissing {
					return e.fail("worktree is missing"), nil
				}
				if i == 0 && !committed {
					if err := e.options.Worktrees.Reset(ctx, runID); err != nil {
						return core.StepResult{}, err
					}
				}
			case core.StepRunAgent:
				if committed {
					continue
				}
				agentCtx, cancel := context.WithCancel(ctx)
				var saveErr error
				result, err := e.options.Agent.Run(agentCtx, core.StepInput{
					Kind: core.StepRunAgent, WorkDir: input.WorkDir, Prompt: stage.Prompt,
					RunID: runID, StepID: stepID, AttemptID: attemptID,
				}, func(id procs.Identity) {
					saveErr = saveIdentity(e.options.Home, runID, attemptID, id)
					if saveErr != nil {
						cancel()
					}
				})
				cancel()
				identityPath, pathErr := attemptFile(e.options.Home, runID, attemptID, identitiesFile)
				if pathErr != nil {
					return core.StepResult{}, pathErr
				}
				if removeErr := os.Remove(identityPath); removeErr != nil && !os.IsNotExist(removeErr) {
					return core.StepResult{}, removeErr
				}
				if saveErr != nil {
					return core.StepResult{}, saveErr
				}
				if err != nil {
					return core.StepResult{}, err
				}
				if result.Status != core.StepSucceeded {
					e.reason = fmt.Sprintf("agent exited with code %d", result.ExitCode)
					return result, nil
				}
				status, err := e.options.Worktrees.Status(ctx, runID)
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
				if err := commitStage(ctx, input.WorkDir, attemptID, i, stage.Name); err != nil {
					return core.StepResult{}, err
				}
			case core.StepPush:
				branch := "onrise/" + runID
				head, err := git(ctx, input.WorkDir, "rev-parse", "HEAD")
				if err != nil {
					return core.StepResult{}, err
				}
				tip, err := remoteTip(ctx, input.WorkDir, branch)
				if err != nil {
					return core.StepResult{}, err
				}
				if tip != head {
					if err := e.options.GitHub.Push(ctx, input.WorkDir, branch, tip); err != nil {
						return core.StepResult{}, err
					}
				}
			case core.StepEnsureDraftPR:
				if _, err := e.options.GitHub.OpenDraftPR(ctx, e.options.Owner, e.options.Repo, "onrise/"+runID, e.options.BaseBranch, e.options.PRTitle, e.options.PRBody); err != nil {
					return core.StepResult{}, err
				}
			case core.StepPostStatus:
				stepID := strconv.Itoa(i) + "/" + string(kind)
				body := fmt.Sprintf("Stage %s completed", stage.Name)
				if _, _, err := e.options.GitHub.PostComment(ctx, e.options.Owner, e.options.Repo, e.options.IssueNumber, runID, stepID, attemptID, body); err != nil {
					return core.StepResult{}, err
				}
			}
			if e.options.Home != "" {
				path, err := attemptFile(e.options.Home, runID, attemptID, stepFile)
				if err != nil {
					return core.StepResult{}, err
				}
				if err := os.Remove(path); err != nil {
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
