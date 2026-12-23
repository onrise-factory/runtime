package pipeline

import (
	"context"
	"errors"
	"fmt"
	"sync"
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
	closeMu sync.Mutex
	pending []*engine.Engine
}

// Close retries any engine shutdown that Run could not complete. The pipeline
// retains ownership of those engines until their backing handles are closed.
func (p *Pipeline) Close() error {
	p.closeMu.Lock()
	defer p.closeMu.Unlock()
	var remaining []*engine.Engine
	var closeErr error
	for _, eng := range p.pending {
		if err := eng.Close(); err != nil {
			remaining = append(remaining, eng)
			closeErr = errors.Join(closeErr, err)
		}
	}
	p.pending = remaining
	return closeErr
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

func (p *Pipeline) Run(ctx context.Context, load LoadResult, runID, baseRef string) (result RunResult, runErr error) {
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
	attemptID := string(attempt.ID)
	eng, err := engine.Open(ctx, p.options.Home, p.options.Store, exec, engine.WithPrelaunchCheck(func() error {
		// Factory #100 Gate 2: bind this attempt's own generation,
		// durably, before DBOS ever launches its workflow. This only
		// mints and persists the value (ownership.BindGeneration is
		// never itself a replay or a signal); AdmitStepLaunch's own
		// ownership.ReadGeneration (below, via exec.admitter) and the
		// host's real fenced launch both read this same file back
		// instead of minting an independent one. A failure here --
		// including ctx already being cancelled -- leaves
		// ensureLaunched's launchOnce holding the error, so DBOS's own
		// Launch never runs and nothing executes.
		_, err := ownership.BindGeneration(p.options.Home, attemptID)
		return err
	}))
	if err != nil {
		return RunResult{}, fmt.Errorf("pipeline: open engine: %w", err)
	}
	// Factory #100's activation: exec.admitter lets compositeExecutor
	// ask Engine.AdmitStepLaunch for a fresh, exact-step grant before
	// every core.StepRunAgent launch this attempt makes. An Agent that
	// does not implement AdmittedAgent (every existing test fake) is
	// unaffected: compositeExecutor falls back to its unmanaged Run
	// call exactly as before. This attempt is never a managed row here
	// -- Start below always writes the legacy, unmanaged one, since
	// WithManagedGeneration is never passed to engine.Open -- so a
	// managed host.Executor (host.WithManagedHost,
	// pipeline.NewManagedHostAgent) refuses every launch this Run
	// drives (RunAdmitted requires a durable managed row with a
	// verified recovery binding); only a plain, non-managed HostAgent
	// actually launches through this path today. Wiring
	// WithManagedGeneration itself -- so a crashed, never-replayed
	// managed attempt resumes under this same admission -- is a
	// separate, still-deferred activation: it requires a self-admission
	// path for a brand-new attempt this process just
	// started, which this package does not yet have.
	exec.admitter = eng
	defer func() {
		if err := eng.Close(); err != nil {
			if errors.Is(err, engine.ErrShutdownIncomplete) {
				p.closeMu.Lock()
				p.pending = append(p.pending, eng)
				p.closeMu.Unlock()
			}
			runErr = errors.Join(runErr, fmt.Errorf("pipeline: close engine: %w", err))
		}
	}()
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
