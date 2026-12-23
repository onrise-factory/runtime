package pipeline

import (
	"context"
	"fmt"
	"os"
	"strconv"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/procs"
	"github.com/onrise-factory/runtime/internal/worktree"
)

// AdmittedAgent is implemented by a production Agent whose real step
// launch the engine's own exact-step admission gates (Factory #100's
// activation): compositeExecutor calls RunAdmitted instead of Run
// whenever both this Agent implements it and admitter is set, passing
// admitter itself and this attempt's own baseCommit straight through.
// RunAdmitted asks admitter for its own grant, atomically, at the
// moment it is about to act -- this package never calls
// AdmitStepLaunch itself, mints an engine.Admission, or holds one
// across two calls. pipeline.HostAgent is the one production
// implementation. Every other Agent -- every existing test fake, and
// any future non-host executor -- keeps going through the unmanaged
// Run path unchanged.
type AdmittedAgent interface {
	RunAdmitted(ctx context.Context, input core.StepInput, admitter engine.StepAdmitter, baseCommit string) (core.StepResult, error)
}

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

	// admitter, set by Pipeline.Run right after engine.Open succeeds,
	// is this attempt's own *engine.Engine. Nil for every direct,
	// engine-less construction (every existing test), which keeps the
	// pre-activation Run path exactly as it always was.
	admitter engine.StepAdmitter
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
				var launchID string
				if kind == core.StepRunAgent {
					launchID = strconv.Itoa(i) + "/" + string(kind)
				}
				if err := writeStep(e.options.Home, e.runID, string(e.attempt.ID), interruptedStep{Stage: stage.Name, Kind: kind, Status: stepInProgress, LaunchID: launchID}); err != nil {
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
				launchID := strconv.Itoa(i) + "/" + string(kind)
				stepInput := core.StepInput{
					Kind: core.StepRunAgent, WorkDir: input.WorkDir, Prompt: stage.Prompt,
					RunID: e.runID, StepID: launchID, AttemptID: string(e.attempt.ID),
				}
				var result core.StepResult
				var err error
				var saveErr error
				if admitted, ok := e.options.Agent.(AdmittedAgent); ok && e.admitter != nil {
					agentCtx, cancel := context.WithCancel(ctx)
					result, err = admitted.RunAdmitted(agentCtx, stepInput, e.admitter, e.attempt.BaseCommit)
					cancel()
				} else {
					agentCtx, cancel := context.WithCancel(ctx)
					result, err = e.options.Agent.Run(agentCtx, stepInput, func(id procs.Identity) {
						saveErr = saveIdentity(e.options.Home, e.runID, string(e.attempt.ID), id)
						if saveErr != nil {
							cancel()
						}
					})
					cancel()
				}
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
