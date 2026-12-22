package pipeline

import (
	"context"
	"errors"
	"fmt"
	"reflect"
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
// into Options.Agent. Pipeline.Run recognizes it by its own concrete
// type, never by a duck-typed method another package could also
// implement: embedding it and overriding Run produces a different
// concrete type, which the type assertion below does not match, so
// embed-and-override can only fall back to the legacy unmanaged path,
// never forge fresh-launch admission for a launch it does not actually
// perform. Identity reporting is not wired through yet (the K2 I5 gap,
// tracked separately); exec still performs the real launch whenever it
// is configured with host.WithFencedHome.
type FencedHostAgent struct{ exec *host.Executor }

// NewFencedHostAgent wraps exec for use as Options.Agent.
func NewFencedHostAgent(exec *host.Executor) FencedHostAgent { return FencedHostAgent{exec: exec} }

func (a FencedHostAgent) Run(ctx context.Context, input core.StepInput, _ func(procs.Identity)) (core.StepResult, error) {
	return a.exec.Run(ctx, input)
}

// fencedHome reports the wrapped executor's own FencedHome, never a
// claimed or duck-typed string: empty when exec was never configured
// with host.WithFencedHome.
func (a FencedHostAgent) fencedHome() string { return a.exec.FencedHome() }

// findHiddenFencedHost looks, by reflection, for a real *host.Executor
// with a non-empty FencedHome anywhere agent embeds one behind an
// exported interface field (exactly the shape a naive core.Executor
// wrapper has) -- never through an unexported field, which reflection
// cannot read the value of, so an override that replaces Run entirely
// (rather than merely forwarding to it) is never followed here. This
// exists only to fail closed on a real fenced host hiding behind a
// wrapper that defeats FencedHostAgent's own concrete-type check,
// never to grant admission: only that exact type does that.
func findHiddenFencedHost(agent Agent) (*host.Executor, bool) {
	if h, ok := any(agent).(*host.Executor); ok {
		if h.FencedHome() != "" {
			return h, true
		}
		return nil, false
	}
	rv := reflect.ValueOf(agent)
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil, false
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Struct {
		return nil, false
	}
	rt := rv.Type()
	for i := 0; i < rv.NumField(); i++ {
		if !rt.Field(i).Anonymous {
			continue
		}
		fv := rv.Field(i)
		if !fv.CanInterface() {
			continue
		}
		inner, ok := fv.Interface().(core.Executor)
		if !ok {
			continue
		}
		if h, ok := inner.(*host.Executor); ok {
			if h.FencedHome() != "" {
				return h, true
			}
		}
	}
	return nil, false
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
	attemptID := string(attempt.ID)
	// Factory #100's activation: managed admission is offered only when
	// Options.Agent is this package's own FencedHostAgent, wrapping the
	// real default host launcher (host.WithFencedHome) for this exact
	// home -- never a wrapped, lookalike, or other-sandbox-level agent
	// -- so every other agent keeps the legacy unmanaged path, never
	// parked on admission it cannot supply. compositeExecutor's own
	// managed field re-checks this same fact at actual execution time.
	fha, isFencedHost := p.options.Agent.(FencedHostAgent)
	managed := isFencedHost && fha.fencedHome() == p.options.Home
	if !managed {
		// A real fenced host hiding behind a wrapper that defeats the
		// concrete-type check above must never silently run unmanaged:
		// that is precisely the unprotected double-launch DBOS replay
		// hazard Factory #100 exists to close.
		if hidden, found := findHiddenFencedHost(p.options.Agent); found && hidden.FencedHome() == p.options.Home {
			return RunResult{}, fmt.Errorf("pipeline: Options.Agent wraps a real fenced host executor (home %q) that it does not expose as pipeline.FencedHostAgent; wrap it with pipeline.NewFencedHostAgent instead of running it unmanaged", hidden.FencedHome())
		}
	}
	exec := &compositeExecutor{options: p.options, factory: load.Factory, runID: runID, attempt: attempt, managed: managed}
	// Bind the generation before Open, so the engine and the host launch
	// read back this same value instead of minting independent ones.
	generation, err := ownership.BindGeneration(p.options.Home, attemptID)
	if err != nil {
		return RunResult{}, fmt.Errorf("pipeline: bind attempt generation: %w", err)
	}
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
