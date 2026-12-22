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
	// evidence (internal/ownership.AttemptDir, host.Executor's default
	// fenced launch) is governed by that evidence alone, never the
	// legacy numeric-group sweep below -- "no numeric restart sweep for
	// governed attempts" (design notes at c104b9b). procs.RecoverManagedAttempt
	// independently re-verifies that evidence rather than trusting a
	// persisted Phase alone, stopping a genuine survivor before
	// ReplaySafe is ever returned. Only currentAttempt's own interrupted
	// step can set ownershipForced: an attempt with more than one stage
	// launches more than once (ownership.LaunchDir, keyed by StepID),
	// and the specific launch that matters here is whichever one
	// current.StepID names -- an unproven attempt the current step
	// record does not name has nothing left to replay or reconcile on
	// its own.
	ownershipForced := false
	if currentAttempt != "" && current.StepID != "" {
		dir, dirErr := ownership.LaunchDir(p.options.Home, currentAttempt, current.StepID)
		if dirErr != nil {
			return dirErr
		}
		if _, statErr := os.Stat(dir); statErr == nil {
			decision, _ := procs.RecoverManagedAttempt(ctx, dir)
			if decision != procs.ReplaySafe {
				ownershipForced = true
			}
		} else if !os.IsNotExist(statErr) {
			return statErr
		}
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
