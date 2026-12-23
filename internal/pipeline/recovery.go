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
	// activeStepID is the one durable launch identity the current
	// attempt's own currently-tracked step would use for a real managed
	// launch, derived only from its own recorded Stage and Kind -- the
	// real recorded active-step identity, never inferred from git
	// history, nor from whatever launch directories merely happen to
	// exist on disk. Only StepRunAgent ever calls ownership.Reserve, so
	// every other kind (and no current attempt at all) leaves this
	// empty, exactly as the legacy/non-managed path always has.
	var activeStepID string
	if currentAttempt != "" && current.Kind == core.StepRunAgent {
		idx := -1
		for i, stage := range load.Factory.Pipeline.Stages {
			if stage.Name == current.Stage {
				idx = i
				break
			}
		}
		if idx < 0 {
			return fmt.Errorf("pipeline: interrupted step stage %q not found in factory %q", current.Stage, load.Factory.Name)
		}
		activeStepID = strconv.Itoa(idx) + "/" + string(current.Kind)
	}
	// Every attempt's own durable ownership evidence is inspected --
	// and, for the current attempt, matched against activeStepID above
	// -- before any survivor sweep, worktree reset or replay below, on
	// every call including one that finds the current step already
	// reset_done: a stored status is never trusted in place of
	// revalidating here. The identities.json sweep that follows never
	// sees anything for a real fenced host launch (nothing populates it
	// there), so it alone is not enough to protect a live leader or
	// verify a dead one, and an earlier attempt's own unresolved launch
	// evidence is exactly as disqualifying as the current attempt's.
	replaySafe := true
	safeAttempt := make(map[string]bool, len(attempts))
	for _, attempt := range attempts {
		expected := ""
		if attempt == currentAttempt {
			expected = activeStepID
		}
		safe, err := ownershipReplaySafe(ctx, p.options.Home, attempt, expected)
		if err != nil {
			return err
		}
		safeAttempt[attempt] = safe
		if !safe {
			replaySafe = false
		}
	}
	// The legacy identities.json sweep is gated per attempt, never for
	// the run as a whole: an attempt whose own managed evidence is not
	// yet proven safe must never be signalled or have its survivor
	// record deleted, but a sibling attempt with no such evidence, or
	// whose own evidence is independently safe, is still swept exactly
	// as before -- one attempt's unresolved evidence never masks
	// another's legacy-only cleanup.
	for _, attempt := range attempts {
		if !safeAttempt[attempt] {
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
	if current.Status == stepResetDone {
		if replaySafe {
			return nil
		}
		// Revalidation found evidence no longer safe: never reset a
		// second time, never signal -- fall through and park
		// needs_reconcile below exactly like any other unsafe decision.
	} else {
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
