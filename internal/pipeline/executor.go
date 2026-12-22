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
	// managed records Pipeline.Run's own admission decision for this
	// exact attempt, taken once before engine.Open: whether to route a
	// FencedHostAgent's real launch through RunManaged at all, rather
	// than the plain Run every other Agent gets. It is a routing
	// decision only -- RunManaged's own real authority comes from ctx's
	// engine-stamped dispatch proof (ownership.ManagedDispatchGeneration),
	// never from this field, so a wrong value here can misroute but can
	// never itself grant a real fenced launch.
	managed bool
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
				stepID := strconv.Itoa(i) + "/" + string(kind)
				stepInput := core.StepInput{
					Kind: core.StepRunAgent, WorkDir: input.WorkDir, Prompt: stage.Prompt,
					RunID: e.runID, StepID: stepID, AttemptID: string(e.attempt.ID),
				}
				agentCtx, cancel := context.WithCancel(ctx)
				var saveErr error
				identityCb := func(id procs.Identity) {
					saveErr = saveIdentity(e.options.Home, e.runID, string(e.attempt.ID), id)
					if saveErr != nil {
						cancel()
					}
				}
				var result core.StepResult
				var err error
				// The real fenced launch boundary lives on *host.Executor
				// itself: its ordinary Run never performs it, and
				// RunManaged accepts no claim of its own -- only agentCtx's
				// own engine-stamped dispatch proof, set once, upstream,
				// by internal/engine's trusted runAttempt for an attempt it
				// has itself just verified is admitted. Routing here
				// through RunManaged only when managed is just that: a
				// route: the real grant was already decided, by the
				// engine, before this call, and lives in agentCtx, not in
				// anything this call supplies.
				if fha, ok := e.options.Agent.(FencedHostAgent); e.managed && ok {
					result, err = fha.RunManaged(agentCtx, stepInput)
				} else {
					result, err = e.options.Agent.Run(agentCtx, stepInput, identityCb)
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
