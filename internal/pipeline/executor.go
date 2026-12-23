package pipeline

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/pipeline/internal/mint"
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

	// admitter is set once, by Pipeline.Run right after engine.Open
	// succeeds: a live *engine.Engine, the one trusted source
	// runGrantedStep may mint a grant from. AdmitStepLaunch re-verifies
	// genuine Store-backed admission on every call -- never a value
	// cached ahead of time.
	admitter stepAdmitter
}

// stepAdmitter is satisfied by *engine.Engine without importing its
// heavy dependencies into mint/grant/host: only the resulting opaque
// mint.Grant crosses those boundaries, never engine.Engine itself.
type stepAdmitter interface {
	AdmitStepLaunch(ctx context.Context, runID, attemptID, baseCommit, step string) (uint64, error)
}

// grantedRunner is implemented by *GrantedAgent. compositeExecutor mints
// a grant only for an Agent that satisfies this interface; any other
// Agent keeps using the plain, grant-less Run.
type grantedRunner interface {
	RunStep(ctx context.Context, input core.StepInput, g mint.Grant) (core.StepResult, error)
}

// runGrantedStep asks e.admitter to admit exactly input's own
// run/attempt/step before minting the one grant authorizing it, then
// hands that grant to granted.RunStep.
func (e *compositeExecutor) runGrantedStep(ctx context.Context, granted grantedRunner, input core.StepInput) (core.StepResult, error) {
	if e.admitter == nil {
		return core.StepResult{}, errors.New("pipeline: managed attempt has no engine admission available")
	}
	generation, err := e.admitter.AdmitStepLaunch(ctx, input.RunID, input.AttemptID, e.attempt.BaseCommit, input.StepID)
	if err != nil {
		return core.StepResult{}, fmt.Errorf("pipeline: step not admitted: %w", err)
	}
	g, err := mint.Mint(input.RunID, input.AttemptID, input.StepID, generation)
	if err != nil {
		return core.StepResult{}, err
	}
	return granted.RunStep(ctx, input, g)
}

// ManagedLaunchSteps is the durable stage order the engine records before
// admitting a recovered attempt. A missing later record is safe only when
// the first stage was fenced before launch authorization.
func (e *compositeExecutor) ManagedLaunchSteps() []string {
	steps := make([]string, len(e.factory.Pipeline.Stages))
	for i := range steps {
		steps[i] = strconv.Itoa(i) + "/" + string(core.StepRunAgent)
	}
	return steps
}

func (e *compositeExecutor) Run(ctx context.Context, input core.StepInput) (core.StepResult, error) {
	for i, stage := range e.factory.Pipeline.Stages {
		committed, err := stageCommitted(ctx, input.WorkDir, string(e.attempt.ID), i)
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
			if e.options.Home != "" {
				if err := writeStep(e.options.Home, e.runID, string(e.attempt.ID), interruptedStep{Stage: stage.Name, Kind: kind, Status: stepInProgress}); err != nil {
					return core.StepResult{}, err
				}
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
				agentCtx, cancel := context.WithCancel(ctx)
				stepInput := core.StepInput{
					Kind: core.StepRunAgent, WorkDir: input.WorkDir, Prompt: stage.Prompt,
					RunID: e.runID, StepID: strconv.Itoa(i) + "/" + string(kind), AttemptID: string(e.attempt.ID),
				}
				var saveErr error
				var result core.StepResult
				var err error
				if granted, ok := e.options.Agent.(grantedRunner); ok {
					result, err = e.runGrantedStep(agentCtx, granted, stepInput)
				} else {
					result, err = e.options.Agent.Run(agentCtx, stepInput, func(id procs.Identity) {
						saveErr = saveIdentity(e.options.Home, e.runID, string(e.attempt.ID), id)
						if saveErr != nil {
							cancel()
						}
					})
				}
				cancel()
				identityPath, pathErr := attemptFile(e.options.Home, e.runID, string(e.attempt.ID), identitiesFile)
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
			case core.StepPush:
				branch := "onrise/" + e.runID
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
				if _, err := e.options.GitHub.OpenDraftPR(ctx, e.options.Owner, e.options.Repo, "onrise/"+e.runID, e.options.BaseBranch, e.options.PRTitle, e.options.PRBody); err != nil {
					return core.StepResult{}, err
				}
			case core.StepPostStatus:
				stepID := strconv.Itoa(i) + "/" + string(kind)
				body := fmt.Sprintf("Stage %s completed", stage.Name)
				if _, _, err := e.options.GitHub.PostComment(ctx, e.options.Owner, e.options.Repo, e.options.IssueNumber, e.runID, stepID, string(e.attempt.ID), body); err != nil {
					return core.StepResult{}, err
				}
			}
			if e.options.Home != "" {
				path, err := attemptFile(e.options.Home, e.runID, string(e.attempt.ID), stepFile)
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
