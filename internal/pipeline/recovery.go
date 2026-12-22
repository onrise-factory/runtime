package pipeline

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/procs"
	_ "modernc.org/sqlite"
)

// Reopen reconstructs the managed *engine.Engine for an attempt this
// Pipeline already created -- a process restart or replacement after
// the original process exited or was replaced, never a fresh
// Pipeline.Run -- using exactly the same admission construction Run
// itself uses: this Pipeline's own options.Agent (the real
// FencedHostAgent bridge Run was given, never a synthetic or
// independently constructed one) and the attempt's own durably bound
// generation, read back via ownership.BindGeneration's idempotent
// publish-or-read-back contract rather than minted again. Nothing here
// decides replay safety or grants admission itself: the caller still
// must call the returned Engine's own Recover, which alone asks the
// verified ownership layer (procs.VerifyLaunchReplaySafe) before ever
// admitting a managed, unadmitted attempt -- exactly the same check
// Pipeline.Recover's own ownershipReplaySafe performs over the
// identical launch evidence. Reopen therefore never passes
// engine.WithFreshLaunchAdmission: that option self-admits only a
// fresh Start's own just-bound row, never an existing attempt's
// retained evidence, and using it here would let a bare known
// generation substitute for proof -- exactly the shortcut this
// package refuses to take.
//
// load must describe the same Factory the attempt was originally
// started against: Reopen does not itself re-validate that against
// any durably recorded value (the engine's own ManagedLaunchSteps
// check inside Recover's proveManagedLaunches does, by rejecting a
// launch-step count or order that no longer matches).
func (p *Pipeline) Reopen(ctx context.Context, load LoadResult, runID string, attempt core.Attempt) (*engine.Engine, error) {
	if load.Err != nil {
		return nil, fmt.Errorf("pipeline: load factory: %w", load.Err)
	}
	if len(load.Errors) > 0 || len(load.Unsupported) > 0 {
		return nil, errors.New("pipeline: factory rejected by loader")
	}
	if runID == "" || attempt.ID == "" || len(load.Factory.Pipeline.Stages) == 0 {
		return nil, errors.New("pipeline: run ID, attempt and stages are required")
	}
	fha, isFencedHost := p.options.Agent.(FencedHostAgent)
	managed := isFencedHost && fha.fencedHome() == p.options.Home
	if isFencedHost && !managed {
		return nil, fmt.Errorf("pipeline: Options.Agent is a FencedHostAgent for home %q, but Options.Home is %q; NewFencedHostAgent must wrap an executor configured with host.WithFencedHome for this exact pipeline's home", fha.fencedHome(), p.options.Home)
	}
	var generation uint64
	var opts []engine.Option
	if managed {
		var err error
		generation, err = ownership.BindGeneration(p.options.Home, string(attempt.ID))
		if err != nil {
			return nil, fmt.Errorf("pipeline: read attempt generation: %w", err)
		}
		opts = []engine.Option{engine.WithManagedGeneration(generation)}
	}
	exec := &compositeExecutor{options: p.options, factory: load.Factory, runID: runID, attempt: attempt, managed: managed, generation: generation}
	// exec itself trusts its own captured runID/attempt/factory for
	// every path that does not read input's own RunID/AttemptID
	// directly (worktree step-progress bookkeeping, the GitHub PR and
	// comment targets, and the fenced-host admission check all do):
	// it is built for this one attempt, not attempt-agnostic.
	// Engine.Recover does not know that -- it inspects every row this
	// home's engine_attempts table holds and dispatches whichever ones
	// it decides are safe to replay through this exact Engine's own
	// core.Executor, the same one for every attempt it ever touches.
	// scoped refuses, before any delegation or side effect, a step for
	// any attempt but the one Reopen was given: a second pending row
	// this process did not call Reopen for is never silently run with
	// this attempt's wrong worktree, run ID or factory.
	scoped := &attemptScopedExecutor{runID: runID, attemptID: string(attempt.ID), inner: exec}
	eng, err := engine.Open(ctx, p.options.Home, p.options.Store, scoped, opts...)
	if err != nil {
		return nil, fmt.Errorf("pipeline: open engine: %w", err)
	}
	return eng, nil
}

// attemptScopedExecutor wraps the real per-attempt compositeExecutor
// Reopen built and refuses, before ever delegating to it, a step whose
// RunID or AttemptID names a different attempt. It still reports
// inner's own ManagedLaunchSteps so Engine's admission check keeps
// seeing the real factory's launch-step manifest, not a default.
type attemptScopedExecutor struct {
	runID, attemptID string
	inner            core.Executor
}

func (e *attemptScopedExecutor) Run(ctx context.Context, input core.StepInput) (core.StepResult, error) {
	if input.RunID != e.runID || input.AttemptID != e.attemptID {
		return core.StepResult{}, fmt.Errorf("pipeline: Reopen's executor is scoped to run %q attempt %q; refusing a step for run %q attempt %q", e.runID, e.attemptID, input.RunID, input.AttemptID)
	}
	return e.inner.Run(ctx, input)
}

func (e *attemptScopedExecutor) ManagedLaunchSteps() []string {
	if provider, ok := e.inner.(interface{ ManagedLaunchSteps() []string }); ok {
		return provider.ManagedLaunchSteps()
	}
	return nil
}

func (p *Pipeline) Recover(ctx context.Context, load LoadResult, runID string) error {
	if !validPart(runID) {
		return errors.New("pipeline: invalid run ID")
	}
	if load.Err != nil {
		return fmt.Errorf("pipeline: load factory: %w", load.Err)
	}
	if len(load.Errors) > 0 || len(load.Unsupported) > 0 {
		return errors.New("pipeline: factory rejected by loader")
	}
	var run core.Run
	if err := p.options.Store.WithTx(ctx, func(tx core.StoreTx) error { var err error; run, err = tx.GetRun(ctx, runID); return err }); err != nil {
		return err
	}
	if run.State.IsTerminal() || run.State == core.RunNeedsReconcile {
		return nil
	}
	attempts, err := p.attempts(ctx, runID)
	if err != nil {
		return err
	}
	var current interruptedStep
	var currentAttempt string
	for _, attempt := range attempts {
		step, err := readStep(p.options.Home, runID, attempt)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if step.Status == stepInProgress || step.Status == stepResetDone || step.Status == stepNeedsReconcile {
			current, currentAttempt = step, attempt
		}
	}
	if current.Status == stepResetDone {
		return nil
	}
	// Every attempt's own durable ownership evidence, inspected before
	// any survivor sweep, worktree reset or replay below -- not just the
	// current one: the identities.json sweep that follows never sees
	// anything for a real fenced host launch (nothing populates it
	// there), so it alone is not enough to protect a live leader or
	// verify a dead one, and an earlier attempt's own unresolved launch
	// evidence is exactly as disqualifying as the current attempt's.
	replaySafe := true
	for _, attempt := range attempts {
		safe, err := ownershipReplaySafe(ctx, p.options.Home, attempt)
		if err != nil {
			return err
		}
		if !safe {
			replaySafe = false
		}
	}
	for _, attempt := range attempts {
		path, err := attemptFile(p.options.Home, runID, attempt, identitiesFile)
		if err != nil {
			return err
		}
		f, err := os.Open(path) //nolint:gosec // validated IDs and checked private attempt directory
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		ids, loadErr := procs.LoadIdentities(f)
		closeErr := f.Close()
		if loadErr != nil {
			return loadErr
		}
		if closeErr != nil {
			return closeErr
		}
		stale, err := procs.FindStale(ids, procs.DefaultLookup)
		if err != nil {
			return err
		}
		for _, id := range stale {
			if err := procs.StopIdentity(ctx, id, procs.StopOptions{}); err != nil && !errors.Is(err, procs.ErrStaleIdentity) {
				return err
			}
		}
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	if run.State == core.RunBlocked || currentAttempt == "" {
		return nil
	}
	label := p.options.StepLabel
	if label == nil {
		label = core.StepKind.Label
	}
	value, ok := label(current.Kind)
	if !ok || (value != core.StepReplaySafe && value != core.StepRequiresHuman) {
		return fmt.Errorf("pipeline: unknown step label for %q", current.Kind)
	}
	if value == core.StepReplaySafe && replaySafe {
		if err := p.options.Worktrees.Reset(ctx, runID); err != nil {
			return err
		}
		current.Status = stepResetDone
		return writeStep(p.options.Home, runID, currentAttempt, current)
	}
	if current.Status != stepNeedsReconcile {
		status, err := p.options.Worktrees.Status(ctx, runID)
		if err != nil {
			return err
		}
		current.Status = stepNeedsReconcile
		if replaySafe {
			current.Reason = "worktree changed by interrupted attempt " + currentAttempt
		} else {
			current.Reason = "managed launch evidence for interrupted attempt " + currentAttempt + " is not verified safe to replay"
		}
		current.Changed, current.Untracked = status.Changed, status.Untracked
		if err := writeStep(p.options.Home, runID, currentAttempt, current); err != nil {
			return err
		}
	}
	return p.options.Store.WithTx(ctx, func(tx core.StoreTx) error {
		latest, err := tx.GetRun(ctx, runID)
		if err != nil {
			return err
		}
		if latest.State == core.RunNeedsReconcile {
			return nil
		}
		if latest.State == core.RunQueued || latest.State == core.RunWaitingApproval {
			if err := tx.UpdateRunState(ctx, runID, latest.Version, core.RunRunning); err != nil {
				return err
			}
			latest.Version++
		}
		return tx.UpdateRunState(ctx, runID, latest.Version, core.RunNeedsReconcile)
	})
}

func (p *Pipeline) attempts(ctx context.Context, runID string) ([]string, error) {
	dbURL := url.URL{Scheme: "file", Path: filepath.Join(p.options.Home, "onrise.db"), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", dbURL.String())
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(ctx, "SELECT id FROM attempts WHERE run_id = ? ORDER BY started_at, id", runID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if !validPart(id) {
			return nil, errors.New("pipeline: invalid attempt ID")
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
