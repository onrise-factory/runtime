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

	// Factory #100 Gate 2: an attempt that minted its own ownership
	// evidence (internal/ownership.AttemptDir, host.Executor's default
	// fenced launch) is governed by that evidence alone, never the
	// legacy numeric-group sweep below -- "no numeric restart sweep for
	// governed attempts" (design notes at c104b9b). procs.RecoverManagedAttempt
	// independently re-verifies that evidence rather than trusting a
	// persisted Phase alone, stopping a genuine survivor before
	// ReplaySafe is ever returned. Only currentAttempt's own interrupted
	// step can set ownershipForced: an attempt with more than one stage
	// launches more than once (ownership.LaunchDir, keyed by StepID).
	// current.StepID names the one launch that matters when it is set;
	// an older interrupted step written before StepID existed has none,
	// and verifyCurrentAttemptOwnership below accounts for every launch
	// this attempt has ever recorded instead, so that case fails closed
	// the same way rather than silently skipping verification. An
	// attempt with no ownership evidence on disk at all keeps using only
	// the legacy sweep below, unchanged.
	ownershipForced := false
	if currentAttempt != "" {
		forced, err := verifyCurrentAttemptOwnership(ctx, p.options.Home, currentAttempt, current.StepID)
		if err != nil {
			return err
		}
		ownershipForced = forced
	}

	for _, attempt := range attempts {
		if _, statErr := os.Stat(ownership.AttemptDir(p.options.Home, attempt)); statErr == nil {
			// Governed by ownership alone (above): never signalled by
			// the legacy sweep, proven-safe or not.
			continue
		}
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
	if value == core.StepReplaySafe && !ownershipForced {
		if err := p.options.Worktrees.Reset(ctx, runID); err != nil {
			return err
		}
		current.Status = stepResetDone
		return writeStep(p.options.Home, runID, currentAttempt, current)
	}
	if current.Status != stepNeedsReconcile {
		current.Status = stepNeedsReconcile
		if ownershipForced {
			current.Reason = "ownership unverified for interrupted attempt " + currentAttempt
		} else {
			status, err := p.options.Worktrees.Status(ctx, runID)
			if err != nil {
				return err
			}
			current.Reason = "worktree changed by interrupted attempt " + currentAttempt
			current.Changed, current.Untracked = status.Changed, status.Untracked
		}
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

// verifyCurrentAttemptOwnership independently re-verifies every ownership
// launch attempt has ever recorded, before the Recover caller above ever
// decides whether its currently-interrupted step is safe to replay. With
// stepID set, it checks the one launch that step names, exactly as
// before. An older interrupted step written before StepID existed has no
// stepID to name a single launch with; rather than treat that as nothing
// to verify -- which would also make the legacy numeric sweep below skip
// the same attempt, since it already finds an ownership.AttemptDir on
// disk, leaving neither path ever confirming cleanup -- every launch
// under attempt's own ownership.LaunchesSubdir is independently
// re-verified instead, failing closed (forced = true) the moment any one
// of them is not itself independently provable ReplaySafe. An attempt
// with no ownership evidence on disk at all -- AttemptDir does not exist
// -- is untouched here, preserving the legacy sweep's own path for it.
func verifyCurrentAttemptOwnership(ctx context.Context, home, attempt, stepID string) (forced bool, err error) {
	if stepID != "" {
		dir, dirErr := ownership.LaunchDir(home, attempt, stepID)
		if dirErr != nil {
			return false, dirErr
		}
		if _, statErr := os.Stat(dir); statErr == nil {
			decision, _ := procs.RecoverManagedAttempt(ctx, dir)
			return decision != procs.ReplaySafe, nil
		} else if !os.IsNotExist(statErr) {
			return false, statErr
		}
		return false, nil
	}

	launchesDir := filepath.Join(ownership.AttemptDir(home, attempt), ownership.LaunchesSubdir)
	entries, readErr := os.ReadDir(launchesDir)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			return false, nil
		}
		return false, readErr
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		decision, _ := procs.RecoverManagedAttempt(ctx, filepath.Join(launchesDir, entry.Name()))
		if decision != procs.ReplaySafe {
			return true, nil
		}
	}
	return false, nil
}

// ReconcileManagedAdmission is Factory #100 Gate 2's recovery-path
// proof: the one production bridge from this package's own,
// independent ownership verification (verifyCurrentAttemptOwnership,
// already proven by Recover's existing legacy-sweep tests) to eng's
// admission seam. It never trusts a durable "admitted" flag across a
// restart -- there is none; AdmitManagedAttempt's own proof is scoped
// to eng's in-memory lifetime -- and it never admits on missing
// evidence alone: only a genuine ReplaySafe verdict, independently
// re-derived here exactly as the legacy sweep re-derives it, is ever
// enough. A denied or unresolved verdict returns nil having admitted
// nothing: the engine's own existing per-step guard then keeps the
// attempt parked at needs_reconcile with no signal, precisely as if
// this call had never run, never duplicating or racing the ownership
// layer's own eventual cleanup.
func (p *Pipeline) ReconcileManagedAdmission(ctx context.Context, eng *engine.Engine, attemptID, stepID string) error {
	forced, err := verifyCurrentAttemptOwnership(ctx, p.options.Home, attemptID, stepID)
	if err != nil {
		return err
	}
	if forced {
		return nil
	}
	generation, _, err := ownership.ReserveGeneration(p.options.Home, attemptID)
	if err != nil {
		return err
	}
	return eng.AdmitManagedAttempt(ctx, attemptID, generation)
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
