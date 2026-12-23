package pipeline

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/procs"
	_ "modernc.org/sqlite"
)

// Reopen reconstructs the managed *engine.Engine for an attempt this
// Pipeline already created -- a restart, never a fresh Pipeline.Run --
// using options.Agent and the attempt's bound generation (read back,
// never re-minted). It grants no admission itself: the caller must call
// the returned Engine's Recover. load must describe the same Factory
// the attempt started against.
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
	// Check runID/attempt is the pairing this home actually recorded.
	persistedRunID, persistedBase, err := p.attemptAssociation(ctx, string(attempt.ID))
	if err != nil {
		return nil, fmt.Errorf("pipeline: reopen attempt %s: %w", attempt.ID, err)
	}
	if persistedRunID != runID || persistedBase != attempt.BaseCommit {
		return nil, fmt.Errorf("pipeline: attempt %s is persisted under run %q base %q, not the given run %q base %q", attempt.ID, persistedRunID, persistedBase, runID, attempt.BaseCommit)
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
	// scoped implements attemptGate so Engine.Recover refuses any row
	// but the one Reopen was given.
	scoped := &attemptScopedExecutor{runID: runID, attemptID: string(attempt.ID), inner: exec}
	eng, err := engine.Open(ctx, p.options.Home, p.options.Store, scoped, opts...)
	if err != nil {
		return nil, fmt.Errorf("pipeline: open engine: %w", err)
	}
	return eng, nil
}

// attemptScopedExecutor refuses, before delegating to the real
// compositeExecutor, a step naming a different run or attempt.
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

// AdmitsAttempt implements engine's attemptGate.
func (e *attemptScopedExecutor) AdmitsAttempt(runID, attemptID string) bool {
	return runID == e.runID && attemptID == e.attemptID
}

// attemptAssociation reads attemptID's run ID and base commit back from
// durable bookkeeping, the same read-only idiom Pipeline.attempts uses.
func (p *Pipeline) attemptAssociation(ctx context.Context, attemptID string) (runID, baseCommit string, err error) {
	dbURL := url.URL{Scheme: "file", Path: filepath.Join(p.options.Home, "onrise.db"), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", dbURL.String())
	if err != nil {
		return "", "", err
	}
	defer func() { _ = db.Close() }()
	if err := db.QueryRowContext(ctx, "SELECT run_id, base_commit FROM attempts WHERE id = ?", attemptID).Scan(&runID, &baseCommit); err != nil {
		return "", "", fmt.Errorf("pipeline: no persisted attempt %s: %w", attemptID, err)
	}
	return runID, baseCommit, nil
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
	// writeStep (executor.go) marks a step in_progress before its real
	// fenced launch runs, so a managed crash in that gap leaves no
	// launch directory above to find. Unmanaged Agents never reach
	// ownership.Reserve, so this never applies to them.
	fha, isFencedHost := p.options.Agent.(FencedHostAgent)
	managed := isFencedHost && fha.fencedHome() == p.options.Home
	// currentLaunchUnproven tracks, separately from the replaySafe
	// aggregate above, whether this in_progress marker names a stage
	// with no launch directory at all -- the one case engine's own
	// pendingRunAgentLaunch (engine.go, #117) also keys off this exact
	// marker to deny, below. A launch directory that does exist but is
	// unsafe for some other verified reason (crossed authorization, a
	// still-live leader) is already caught by its own check once
	// admitted, so that case keeps the marker's prior needs_reconcile
	// handling unchanged.
	var currentLaunchUnproven bool
	if managed && current.Kind == core.StepRunAgent && current.Status == stepInProgress {
		stages := load.Factory.Pipeline.Stages
		idx := current.StageIndex
		// idx is this marker's own durable position, never re-derived by
		// name: a reordered factory could otherwise point this at a
		// different stage's directory. A legacy marker (StageIndexKnown
		// false) defaults idx to 0, ambiguous with a genuinely known 0
		// once a second stage exists; harmless on a single-stage factory.
		if idx < 0 || idx >= len(stages) || stages[idx].Name != current.Stage || (!current.StageIndexKnown && len(stages) > 1) {
			replaySafe = false
			currentLaunchUnproven = true
		} else {
			dir, err := ownership.LaunchDir(p.options.Home, currentAttempt, strconv.Itoa(idx)+"/"+string(current.Kind))
			if err != nil {
				return err
			}
			if _, statErr := os.Stat(dir); errors.Is(statErr, os.ErrNotExist) {
				replaySafe = false
				currentLaunchUnproven = true
			} else {
				safe, err := reconcileLaunch(ctx, dir)
				if err != nil {
					return err
				}
				if !safe {
					replaySafe = false
				}
			}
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
	// currentLaunchUnproven's own in_progress marker, with no
	// independent launch evidence to back it, is exactly what a later
	// direct engine.Recover (reached through Reopen, bypassing this
	// method entirely) depends on to keep refusing the same stale
	// prefix. Overwriting it to needs_reconcile here would erase that
	// proof and let such a call admit it. Record the run-level
	// reconciliation below as usual; leave this one marker untouched.
	if current.Status != stepNeedsReconcile && !currentLaunchUnproven {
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
