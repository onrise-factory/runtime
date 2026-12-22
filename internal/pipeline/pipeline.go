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
	"github.com/onrise-factory/runtime/internal/executor/host"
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

// FencedHostAgent is the only sanctioned production bridge from a
// selected *host.Executor (executor.Select(0, ...) always returns one)
// into Options.Agent. Admission is never decided by this type's shape
// or by detecting it through a wrapper, and never by any state stored
// on exec: its ordinary Run (used for every unmanaged and non-host
// caller) never performs the real fenced launch at all, and
// RunManaged below -- called only by compositeExecutor, only for a
// managed attempt, passing the generation directly -- is the single
// trusted path in. No embedding, aliasing or opaque delegation around
// FencedHostAgent can forge that call, and none needs detecting:
// without it, exec's own Run refuses the real fenced launch outright,
// whatever shape the caller used to reach that call. Identity
// reporting is not wired through yet (the K2 I5 gap, tracked
// separately).
type FencedHostAgent struct{ exec *host.Executor }

// NewFencedHostAgent wraps exec for use as Options.Agent. It rejects a
// nil exec immediately rather than let a later call panic or silently
// no-op.
func NewFencedHostAgent(exec *host.Executor) (FencedHostAgent, error) {
	if exec == nil {
		return FencedHostAgent{}, errors.New("pipeline: NewFencedHostAgent requires a non-nil *host.Executor")
	}
	return FencedHostAgent{exec: exec}, nil
}

func (a FencedHostAgent) Run(ctx context.Context, input core.StepInput, _ func(procs.Identity)) (core.StepResult, error) {
	if a.exec == nil {
		return core.StepResult{}, errors.New("pipeline: FencedHostAgent has a nil executor")
	}
	return a.exec.Run(ctx, input)
}

// RunManaged invokes the real fenced launch directly. It passes no
// generation or other claim of its own: exec.RunManaged accepts
// nothing but ctx's own dispatch proof, stamped only by
// internal/engine's trusted dispatch -- via the single, sealed
// ownership.DispatchMinter that process ever obtains -- for an
// attempt it has itself just verified is admitted. A wrapper,
// embedding or alias around FencedHostAgent reaching this same method
// gets exactly the same ctx-bound answer: there is no separate
// authority here for it to inherit, forge, or that compositeExecutor's
// own managed decision could mistakenly grant it.
func (a FencedHostAgent) RunManaged(ctx context.Context, input core.StepInput) (core.StepResult, error) {
	if a.exec == nil {
		return core.StepResult{}, errors.New("pipeline: FencedHostAgent has a nil executor")
	}
	return a.exec.RunManaged(ctx, input)
}

// fencedHome reports the wrapped executor's own FencedHome, never a
// claimed or duck-typed string, and never panics on a nil or zero-value
// FencedHostAgent: empty when exec is nil or was never configured with
// host.WithFencedHome.
func (a FencedHostAgent) fencedHome() string {
	if a.exec == nil {
		return ""
	}
	return a.exec.FencedHome()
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
	// Factory #100's activation: managed admission is offered only when
	// Options.Agent is this package's own FencedHostAgent, wrapping the
	// real default host launcher (host.WithFencedHome) for this exact
	// home -- never a wrapped, lookalike, or other-sandbox-level agent
	// -- so every other agent keeps the legacy unmanaged path, never
	// parked on admission it cannot supply. A caller that explicitly
	// constructed FencedHostAgent but for the wrong home, or wrapping a
	// nil or unconfigured executor, has a real configuration bug: fail
	// closed here, before any run or worktree exists, rather than
	// silently falling back to the unmanaged path for it.
	fha, isFencedHost := p.options.Agent.(FencedHostAgent)
	managed := isFencedHost && fha.fencedHome() == p.options.Home
	if isFencedHost && !managed {
		return RunResult{}, fmt.Errorf("pipeline: Options.Agent is a FencedHostAgent for home %q, but Options.Home is %q; NewFencedHostAgent must wrap an executor configured with host.WithFencedHome for this exact pipeline's home", fha.fencedHome(), p.options.Home)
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
	attemptID := string(attempt.ID)
	// Bind the generation before Open, so the engine reads back this
	// same value instead of minting an independent one; the real host
	// launch no longer takes a generation at all, reading its own back
	// from the engine's ctx-stamped dispatch proof instead.
	generation, err := ownership.BindGeneration(p.options.Home, attemptID)
	if err != nil {
		return RunResult{}, fmt.Errorf("pipeline: bind attempt generation: %w", err)
	}
	exec := &compositeExecutor{options: p.options, factory: load.Factory, runID: runID, attempt: attempt, managed: managed}
	var opts []engine.Option
	if managed {
		opts = []engine.Option{engine.WithManagedGeneration(generation), engine.WithFreshLaunchAdmission()}
	}
	eng, err := engine.Open(ctx, p.options.Home, p.options.Store, exec, opts...)
	if err != nil {
		return RunResult{}, fmt.Errorf("pipeline: open engine: %w", err)
	}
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
