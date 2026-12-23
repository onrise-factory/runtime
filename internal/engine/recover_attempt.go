package engine

import (
	"context"
	"errors"
	"fmt"

	tdbos "github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/onrise-factory/runtime/internal/core"
)

// ErrAttemptRunMismatch means RecoverAttempt was asked to recover attemptID
// under a runID that does not match this package's own bookkeeping for it.
// Returned before any mutation: the mismatched call changes nothing.
var ErrAttemptRunMismatch = errors.New("engine: attempt does not belong to the given run")

// ErrAttemptUnknown means RecoverAttempt found neither this package's own
// attemptRow nor a matching unfinished core.Store intent for runID and
// attemptID together. There is nothing to recover, and nothing was
// mutated.
var ErrAttemptUnknown = errors.New("engine: no recoverable attempt for this run and attempt ID")

// RecoverAttempt is Recover's narrow counterpart: a fresh process that
// already knows exactly which run and attempt it owns -- a pipeline
// restarting a single managed attempt, for instance -- resumes that one
// attempt without Recover's own scan over every row this package's
// bookkeeping or core.Store currently holds. Everything it does -- the
// ownership-verified admission check, the missing-workflow dispatch and
// the pending-decision redelivery -- is scoped to exactly runID and
// attemptID: no other attempt is admitted, redelivered, dispatched or
// moved to needs_reconcile by this call, and it never re-creates a run
// via Start nor lets one attempt's recovery dispatch or resume a
// different one's workflow.
//
// It still depends on ensureLaunched, exactly as Start, WaitForEvent and
// Recover already do: DBOS Launch, and this package's own one-time
// managed-attempt claim and inactive-executor claim, happen at most once
// per Engine regardless of which of those four callers triggers it first.
// Recover's own doc comment describes that one-time cost; this method
// changes nothing about it and adds no further home-wide scan of its
// own.
//
// Before any mutation, RecoverAttempt fails closed: a runID that does
// not match attemptID's own bookkeeping (ErrAttemptRunMismatch), or an
// attempt this package has no bookkeeping row for at all and that
// core.Store also never recorded intent for under this exact runID
// (ErrAttemptUnknown), both return an error without touching anything.
// A managed attempt whose launch evidence cannot be proven safe to
// replay is left exactly where Recover would leave it: parked at
// needs_reconcile, never admitted, never dispatched, never signalled.
func (e *Engine) RecoverAttempt(ctx context.Context, runID, attemptID string) error {
	if err := e.ensureLaunched(); err != nil {
		return err
	}

	row, err := e.loadAttemptRow(ctx, attemptID)
	if err != nil {
		if !isNoRows(err) {
			return err
		}
		return e.recoverMissingAttemptRow(ctx, runID, attemptID)
	}
	if row.RunID != runID {
		return fmt.Errorf("%w: attempt %s belongs to run %s", ErrAttemptRunMismatch, attemptID, row.RunID)
	}

	run, err := e.getRun(ctx, runID)
	if err != nil {
		return err
	}
	if run.State.IsTerminal() {
		return nil
	}

	if row.Managed && !e.isAttemptAdmittedNow(attemptID) {
		if e.hasClaim(attemptID) && e.proveManagedLaunches(ctx, row) {
			e.admitted.Store(attemptID, row.Generation)
		}
	}

	if _, err := tdbos.RetrieveWorkflow[attemptResult](e.ctx, attemptID); err != nil {
		if !errors.Is(err, tdbos.ErrNonExistentWorkflow) {
			return err
		}
		if row.Managed && !e.isAttemptAdmittedNow(attemptID) {
			return e.markNeedsReconcile(ctx, runID)
		}
		if err := e.ensureRunning(ctx, runID); err != nil {
			return err
		}
		if _, werr := tdbos.RunWorkflow(e.ctx, e.runAttempt, attemptInput{AttemptID: attemptID}, tdbos.WithWorkflowID(attemptID)); werr != nil {
			return werr
		}
	}

	if row.Decided && !row.Delivered {
		run, err := e.getRun(ctx, runID)
		if err != nil {
			return err
		}
		if run.State == core.RunWaitingApproval {
			if err := e.deliverAndMarkDecision(ctx, attemptID, row.Gate, row.DecisionApprover, row.DecisionApproved); err != nil {
				return err
			}
		}
	}
	return nil
}

// recoverMissingAttemptRow handles RecoverAttempt's call for an attempt
// this package's own bookkeeping has no row for at all. It is the
// single-row equivalent of Recover's own listUnfinishedStoreAttempts scan
// (fix round 4, issue 1), scoped to exactly runID and attemptID: a crash
// between Start's two writes leaves core.Store's intent durably recorded
// with no attemptRow to resume from, so the run is moved to
// needs_reconcile instead of guessed at. If core.Store never recorded
// this runID+attemptID pair either, there is nothing to recover and
// nothing is mutated.
func (e *Engine) recoverMissingAttemptRow(ctx context.Context, runID, attemptID string) error {
	var state string
	err := e.db.QueryRowContext(ctx, `
		SELECT r.state FROM attempts a
		JOIN runs r ON r.id = a.run_id
		WHERE a.id = ? AND a.run_id = ? AND r.state IN ('queued', 'running', 'waiting_approval')
	`, attemptID, runID).Scan(&state)
	if err != nil {
		if isNoRows(err) {
			return fmt.Errorf("%w: run %s attempt %s", ErrAttemptUnknown, runID, attemptID)
		}
		return fmt.Errorf("engine: load unfinished store attempt %s: %w", attemptID, err)
	}
	return e.markNeedsReconcile(ctx, runID)
}
