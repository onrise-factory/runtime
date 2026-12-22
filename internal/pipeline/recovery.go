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
	// evidence is governed by that evidence alone, never the legacy
	// numeric-group sweep below ("no numeric restart sweep for governed
	// attempts", design notes at c104b9b). verifyCurrentAttemptOwnership
	// checks every shape that evidence can take, regardless of StepID; an
	// attempt with none of those shapes keeps using only the legacy sweep
	// below, unchanged. Every governed attempt is verified here, not only
	// currentAttempt: an earlier attempt's own unproven cleanup must block
	// a later attempt's reset/replay exactly as the current attempt's own
	// would, before either ever happens (pass 2 review, blocker 3).
	ownershipForced := false
	earlierOwnershipUnverified := false
	for _, attempt := range attempts {
		if _, statErr := os.Stat(ownership.AttemptDir(p.options.Home, attempt)); statErr != nil {
			continue // no ownership evidence: the legacy sweep below handles this attempt
		}
		// The launch-match requirement inside verifyCurrentAttemptOwnership
		// only makes sense for the current attempt's own, genuinely
		// interrupted run_agent step -- no other step kind, and no other
		// attempt, ever has a StepID a launch could be keyed to (blocker
		// 4). Every governed attempt's existing launches are still fully
		// verified regardless; only the "stepID names a launch missing
		// from evidence" check is scoped this way.
		stepID := ""
		if attempt == currentAttempt && current.Kind == core.StepRunAgent {
			stepID = current.StepID
		}
		forced, err := verifyCurrentAttemptOwnership(ctx, p.options.Home, attempt, stepID)
		if err != nil {
			return err
		}
		if !forced {
			continue
		}
		if attempt == currentAttempt {
			ownershipForced = true
		} else {
			earlierOwnershipUnverified = true
		}
	}

	for _, attempt := range attempts {
		if _, statErr := os.Stat(ownership.AttemptDir(p.options.Home, attempt)); statErr == nil {
			// Governed by ownership alone (verified above): never
			// signalled by the legacy sweep, proven-safe or not.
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
	if earlierOwnershipUnverified {
		// An earlier attempt's own cleanup is still unproven: never reset
		// or replay currentAttempt's step while that is true, and never
		// attribute the cause to currentAttempt's own record -- it is
		// left exactly as it was, with no reason or status signal written
		// to it, only the run itself moved to needs_reconcile.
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

// verifyCurrentAttemptOwnership independently re-verifies every shape
// attempt's own ownership evidence can take, regardless of stepID: the
// pre-c794d75 layout's single record directly at AttemptDir (an attempt
// launched by that binary, recovered by this one), and every launch
// under LaunchesSubdir, not only the one stepID names -- an older step
// written before StepID existed has none, and even a current stepID can
// be missing or altered relative to what evidence actually recorded. Any
// launch not itself provable ReplaySafe forces reconciliation; so does
// stepID naming a launch that evidence does not contain while other
// evidence for the attempt does. No evidence in either shape leaves the
// legacy numeric sweep below to handle it, unchanged.
func verifyCurrentAttemptOwnership(ctx context.Context, home, attempt, stepID string) (forced bool, err error) {
	attemptDir := ownership.AttemptDir(home, attempt)

	hasOldRecord, recordErr := hasOwnershipRecord(ctx, attemptDir)
	if recordErr != nil {
		// Never abort Recover on unreadable evidence: force
		// reconciliation like an unproven launch, not an error.
		return true, nil
	}
	if hasOldRecord {
		decision, _ := procs.RecoverManagedAttempt(ctx, attemptDir)
		if decision != procs.ReplaySafe {
			return true, nil
		}
	}

	launchesDir := filepath.Join(attemptDir, ownership.LaunchesSubdir)
	entries, readErr := os.ReadDir(launchesDir)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			return false, nil // no evidence in either shape: legacy sweep handles it
		}
		return false, readErr
	}

	var expectedID string
	if stepID != "" {
		expectedID, err = ownership.LaunchID(attempt, stepID)
		if err != nil {
			return false, err
		}
	}
	foundExpected := expectedID == ""
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if entry.Name() == expectedID {
			foundExpected = true
		}
		decision, _ := procs.RecoverManagedAttempt(ctx, filepath.Join(launchesDir, entry.Name()))
		if decision != procs.ReplaySafe {
			return true, nil
		}
	}
	return !foundExpected, nil
}

// hasOwnershipRecord reports whether dir already holds an ownership
// record (the pre-c794d75 layout's shape), as opposed to an AttemptDir
// that exists only for its GenerationFile or does not exist at all. Any
// other error, malformed evidence included, propagates, never read as
// "no record".
func hasOwnershipRecord(ctx context.Context, dir string) (bool, error) {
	lock, err := ownership.Acquire(ctx, dir)
	if err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	defer func() { _ = lock.Close() }()
	if _, readErr := lock.Read(); readErr != nil {
		if os.IsNotExist(readErr) {
			return false, nil
		}
		return false, readErr
	}
	return true, nil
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
