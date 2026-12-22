package pipeline

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/github"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/procs"
	"github.com/onrise-factory/runtime/internal/worktree"
)

type LoadResult struct {
	Factory     csfs.Factory
	Errors      csfs.Errors
	Unsupported []csfs.UnsupportedError
	Err         error
}

type Worktrees interface {
	Create(context.Context, string, string) (string, error)
	Status(context.Context, string) (worktree.StatusInfo, error)
	Reset(context.Context, string) error
}

type GitHub interface {
	Push(context.Context, string, string, string) error
	OpenDraftPR(context.Context, string, string, string, string, string, string) (github.PullRequest, error)
	PostComment(context.Context, string, string, int, string, string, string, string) (github.Comment, bool, error)
}

type Agent interface {
	Run(context.Context, core.StepInput, func(procs.Identity)) (core.StepResult, error)
}

type Options struct {
	Home        string
	Store       core.Store
	Worktrees   Worktrees
	Agent       Agent
	StepLabel   func(core.StepKind) (core.StepLabel, bool)
	GitHub      GitHub
	Owner       string
	Repo        string
	BaseBranch  string
	PRTitle     string
	PRBody      string
	IssueNumber int
}

type Pipeline struct {
	options Options

	// onDeferredRecoveryCloseForTest, if set, is called once a detached
	// reconcileManagedEngine goroutine (recoveryStepAwaitBound's own
	// ceiling elapsed while a step was still genuinely executing) has
	// actually closed its own Engine -- a determinism seam for a Close
	// this package can no longer wait for synchronously (pass 4 review,
	// finding 2). Always nil in production.
	onDeferredRecoveryCloseForTest func()
}

type RunResult struct {
	Run     core.Run
	Attempt core.Attempt
	Reason  string
}

func New(options Options) (*Pipeline, error) {
	if options.Home == "" || options.Store == nil || options.Worktrees == nil || options.Agent == nil || options.GitHub == nil || options.Owner == "" || options.Repo == "" || options.BaseBranch == "" || options.PRTitle == "" || options.IssueNumber <= 0 {
		return nil, errors.New("pipeline: missing required option")
	}
	if options.StepLabel == nil {
		options.StepLabel = core.StepKind.Label
	}
	return &Pipeline{options: options}, nil
}

func (p *Pipeline) Run(ctx context.Context, load LoadResult, runID, baseRef string) (RunResult, error) {
	if load.Err != nil {
		return RunResult{}, fmt.Errorf("pipeline: load factory: %w", load.Err)
	}
	if len(load.Errors) > 0 || len(load.Unsupported) > 0 {
		return RunResult{}, errors.New("pipeline: factory rejected by loader")
	}
	if runID == "" || baseRef == "" || len(load.Factory.Pipeline.Stages) == 0 {
		return RunResult{}, errors.New("pipeline: run ID, base ref and stages are required")
	}
	run := core.Run{ID: runID, Factory: load.Factory.Name, State: core.RunQueued, CreatedAt: time.Now().UTC(), Version: 1}
	if err := p.options.Store.WithTx(ctx, func(tx core.StoreTx) error { return tx.CreateRun(ctx, run) }); err != nil {
		return RunResult{}, fmt.Errorf("pipeline: create run: %w", err)
	}
	base, err := p.options.Worktrees.Create(ctx, runID, baseRef)
	if err != nil {
		return RunResult{}, fmt.Errorf("pipeline: create worktree: %w", err)
	}
	attempt := core.Attempt{ID: core.NewAttemptID(), BaseCommit: base, StartedAt: time.Now().UTC()}
	exec := &compositeExecutor{options: p.options, factory: load.Factory, runID: runID, attempt: attempt}
	// Factory #100 Gate 2, activated by default (no flag): every attempt
	// this call ever starts carries a brand-new AttemptID (just minted
	// above), so ownership.ReserveGeneration's own fresh=true result is
	// this call's positive proof -- not inferred from the file's mere
	// existence -- that nothing could have authorized it before. Start
	// binds that generation and admits on it immediately; see
	// WithManagedGenerationProvider for why admitting here is safe only
	// because of that proof, and what a non-fresh result (never expected
	// on this, Run's own call path, but defended anyway) leaves parked.
	var eng *engine.Engine
	eng, err = engine.Open(ctx, p.options.Home, p.options.Store, exec,
		engine.WithManagedGenerationProvider(
			func(_ context.Context, _ string, attempt core.Attempt) (uint64, bool, error) {
				return ownership.ReserveGeneration(p.options.Home, string(attempt.ID))
			},
		),
		// Start's own Launch (ensureLaunched) replays EVERY still-pending
		// workflow sharing this home's onrise.db, not only the attempt
		// this call just started -- a foreign, unverified managed replay
		// must never be admitted through this call's own runID-scoped
		// exec/factory, and a foreign legacy/unmanaged row (no admission
		// gate protects it at all) must never execute under it either
		// (pass 3 review, blockers 1 and 2): WithRunScope and
		// crossRunRecoveryAdmissionCheck are the same production wiring
		// reconcileManagedEngine already uses for recovery, so this fresh
		// Start path is never the one place that sweep goes unguarded.
		engine.WithRunScope(runID),
		engine.WithRecoveryAdmissionCheck(p.crossRunRecoveryAdmissionCheck(runID, &eng)),
	)
	if err != nil {
		return RunResult{}, fmt.Errorf("pipeline: open engine: %w", err)
	}
	defer func() { _ = eng.Close() }()
	if err := eng.Start(ctx, runID, attempt, ""); err != nil {
		return RunResult{}, fmt.Errorf("pipeline: start engine: %w", err)
	}
	if err := p.options.Store.WithTx(ctx, func(tx core.StoreTx) error {
		run, err = tx.GetRun(ctx, runID)
		return err
	}); err != nil {
		return RunResult{}, fmt.Errorf("pipeline: read run: %w", err)
	}
	return RunResult{Run: run, Attempt: attempt, Reason: exec.reason}, nil
}
