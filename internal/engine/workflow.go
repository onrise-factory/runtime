package engine

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"time"

	tdbos "github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/onrise-factory/runtime/internal/core"
)

// attemptInput is the workflow's checkpointed input: just the attempt ID.
// Everything else the workflow needs is loaded from this package's own
// attemptRow bookkeeping, so the same input works whether this is a fresh
// Start in this process or a replay DBOS's own Launch() drives in a
// different one.
type attemptInput struct {
	AttemptID string
}

// attemptResult is the workflow's checkpointed return value.
type attemptResult struct {
	Done bool
}

// approvalDecision is one approval or rejection delivered to an attempt
// waiting at its gate.
type approvalDecision struct {
	Gate     string `json:"gate"`
	Approver string `json:"approver"`
	Approved bool   `json:"approved"`
}

// ensureEngineTables creates this package's own bookkeeping table in the
// shared onrise.db file, independent of (and never conflicting with)
// either DBOS's own dbos_*-prefixed system tables or the Store's
// migration-tracked tables (AC7). A row is never deleted once written:
// Send's idempotent-duplicate check (fix round 3, S06) and Cancel's
// terminal-run no-op (S07) both need to tell, after a run has already
// reached a terminal state, whether a given decision was the one that
// got it there — information that is gone the moment the row is. An
// already-finished attempt's row is harmless for Recover to see again:
// tdbos.RetrieveWorkflow already finds its (terminal) DBOS workflow and
// Recover does nothing further for it.
func ensureEngineTables(db *sql.DB) error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS engine_attempts (
		attempt_id        TEXT PRIMARY KEY,
		run_id            TEXT NOT NULL,
		gate              TEXT NOT NULL,
		base_commit       TEXT NOT NULL,
		work_dir          TEXT NOT NULL,
		decided           INTEGER NOT NULL DEFAULT 0,
		decision_approver TEXT NOT NULL DEFAULT '',
		decision_approved INTEGER NOT NULL DEFAULT 0,
		delivered         INTEGER NOT NULL DEFAULT 0,
		managed           INTEGER NOT NULL DEFAULT 0,
		generation        INTEGER NOT NULL DEFAULT 0
	)`)
	if err != nil {
		return fmt.Errorf("engine: create engine_attempts table: %w", err)
	}
	// Additive columns for an older-binary onrise.db; already-migrated is a no-op.
	for _, alter := range []string{
		`ALTER TABLE engine_attempts ADD COLUMN managed INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE engine_attempts ADD COLUMN generation INTEGER NOT NULL DEFAULT 0`,
	} {
		if _, err := db.Exec(alter); err != nil && !isDuplicateColumnErr(err) {
			return fmt.Errorf("engine: migrate engine_attempts table: %w", err)
		}
	}
	return nil
}

func isDuplicateColumnErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "duplicate column name")
}

func isUniqueConstraintErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// saveAttemptRow inserts or updates row's legacy bookkeeping, guarded by
// WHERE to a no-op (touched=false) against an already-managed row.
func (e *Engine) saveAttemptRow(ctx context.Context, row attemptRow) (touched bool, err error) {
	result, err := e.db.ExecContext(ctx,
		`INSERT INTO engine_attempts (attempt_id, run_id, gate, base_commit, work_dir, decided, decision_approver, decision_approved, delivered)
		 VALUES (?, ?, ?, ?, ?, 0, '', 0, 0)
		 ON CONFLICT(attempt_id) DO UPDATE SET
		   run_id = excluded.run_id,
		   gate = excluded.gate,
		   base_commit = excluded.base_commit,
		   work_dir = excluded.work_dir,
		   decided = excluded.decided,
		   decision_approver = excluded.decision_approver,
		   decision_approved = excluded.decision_approved,
		   delivered = excluded.delivered
		 WHERE engine_attempts.managed = 0`,
		row.AttemptID, row.RunID, row.Gate, row.BaseCommit, row.WorkDir,
	)
	if err != nil {
		return false, fmt.Errorf("engine: save attempt %s: %w", row.AttemptID, err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("engine: save attempt %s: %w", row.AttemptID, err)
	}
	return n != 0, nil
}

// bindManagedAttempt atomically inserts row managed at generation (zero
// refused); any existing row is left untouched, ErrManagedAttemptConflict.
func (e *Engine) bindManagedAttempt(ctx context.Context, row attemptRow, generation uint64) error {
	if generation == 0 {
		return fmt.Errorf("%w: attempt %s", ErrManagedProofRequired, row.AttemptID)
	}
	result, err := e.db.ExecContext(ctx,
		`INSERT INTO engine_attempts (attempt_id, run_id, gate, base_commit, work_dir, managed, generation, decided, decision_approver, decision_approved, delivered)
		 VALUES (?, ?, ?, ?, ?, 1, ?, 0, '', 0, 0)
		 ON CONFLICT(attempt_id) DO NOTHING`,
		row.AttemptID, row.RunID, row.Gate, row.BaseCommit, row.WorkDir, generation,
	)
	if err != nil {
		if isUniqueConstraintErr(err) {
			return fmt.Errorf("%w: attempt %s", ErrManagedAttemptConflict, row.AttemptID)
		}
		return fmt.Errorf("engine: bind managed attempt %s: %w", row.AttemptID, err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("engine: bind managed attempt %s: %w", row.AttemptID, err)
	}
	if n == 0 {
		return fmt.Errorf("%w: attempt %s", ErrManagedAttemptConflict, row.AttemptID)
	}
	return nil
}

// isAttemptManagedNow re-reads attemptID's managed marker fresh.
func (e *Engine) isAttemptManagedNow(attemptID string) (bool, error) {
	var managed bool
	err := e.db.QueryRowContext(context.Background(),
		`SELECT managed FROM engine_attempts WHERE attempt_id = ?`, attemptID,
	).Scan(&managed)
	if err != nil {
		return false, fmt.Errorf("engine: check managed marker for attempt %s: %w", attemptID, err)
	}
	return managed, nil
}

// isAttemptAdmittedNow reports whether attemptID is admitted in this
// process's own lifetime -- never stale, since admitted isn't persisted.
func (e *Engine) isAttemptAdmittedNow(attemptID string) bool {
	_, ok := e.admitted.Load(attemptID)
	return ok
}

// admissionPollInterval is plain polling, not a DBOS primitive.
const admissionPollInterval = 20 * time.Millisecond

// awaitAdmission marks runID needs_reconcile, then blocks until admitted
// or ctx is cancelled. This, not Recover's own loop, is where a managed
// attempt's step closure actually re-parks on every replay -- a fresh
// Start, DBOS's own automatic resume of a still-PENDING workflow on
// Launch, or Recover's redelivery pass all land here -- so
// recoveryAdmissionCheck is called from here, once, before the poll
// loop starts: the one place that covers every one of those re-entries
// without duplicating the check at each of them.
//
// While parked, attemptID's own stepExecs record (if any -- there
// always is one in production, via ensureStepExec/preregisterStepExec)
// is marked parkedForAdmission: the one state AwaitStepExecutionDone may
// still treat as safe to abandon even though execution has not started,
// since an admission verdict a live leader elsewhere may legitimately
// keep denying for as long as that leader runs may genuinely never come
// (pass 2 review, blocker 3). The mark is cleared the instant admission
// succeeds, strictly before returning, so a caller sampling
// AwaitStepExecutionDone in the narrow window between that and the
// caller's own next real step correctly waits rather than wrongly
// treating the now-imminent execution as abandonable.
func (e *Engine) awaitAdmission(ctx context.Context, runID, attemptID string) error {
	if err := e.markNeedsReconcile(context.Background(), runID); err != nil {
		return err
	}
	if se := e.lookupStepExec(attemptID); se != nil {
		se.parkedForAdmission.Store(true)
	}
	if e.recoveryAdmissionCheck != nil && !e.isAttemptAdmittedNow(attemptID) {
		if err := e.recoveryAdmissionCheck(ctx, attemptID); err != nil {
			return err
		}
	}
	for {
		if e.isAttemptAdmittedNow(attemptID) {
			if se := e.lookupStepExec(attemptID); se != nil {
				se.parkedForAdmission.Store(false)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(admissionPollInterval):
		}
	}
}

// parkForAdmission wraps awaitAdmission with Cancel's ensureStepExec, for call sites outside RunAsStep.
func (e *Engine) parkForAdmission(runID, attemptID string) error {
	ctx, se := e.ensureStepExec(attemptID)
	defer e.endStepExec(attemptID, se)
	return e.awaitAdmission(ctx, runID, attemptID)
}

// awaitRunScope blocks, bounded only by ctx, for a row this Engine
// instance's own WithRunScope says it must never execute: there is
// nothing here for any check to ever resolve (unlike awaitAdmission's
// poll loop) -- only that other run's own, correctly-scoped Engine can
// ever admit or run it. Marking parkedForAdmission lets
// AwaitStepExecutionDone and Close safely abandon this wait exactly as
// they already do for an unresolved admission verdict, instead of
// waiting on a done channel nothing will ever close for the right
// reason.
func (e *Engine) awaitRunScope(ctx context.Context, attemptID string) error {
	if se := e.lookupStepExec(attemptID); se != nil {
		se.parkedForAdmission.Store(true)
	}
	<-ctx.Done()
	return ctx.Err()
}

// enforceRunScopeAfterStep re-checks the exact guard awaitRunScope's own
// embedded call (inside RunAsStep's closure, above) enforces on a step's
// first-ever execution -- but RunAsStep only ever runs that closure
// once: once a step is durably checkpointed successful, DBOS's own
// replay (Launch, or this package's own Recover, either landing in a
// process whose own WithRunScope may by then disagree) returns the
// memoized result without ever invoking the closure again (RunAsStep's
// own doc comment: unlike a workflow-cancelled step, a completed one's
// outcome IS checkpointed). The row was foreign to this engine the
// instant this call reads it, yet nothing downstream of RunAsStep ever
// re-checked that -- runAttempt's own post-step effects
// (ensureWaitingApproval/signalWaiter, finishRun,
// recordApprovalAndFinish) ran unconditionally on every such re-entry,
// managed or legacy alike, letting a replay in the wrong engine signal
// or finish a run it was never scoped to touch (pass 4 review, finding
// 1). Called fresh on every re-entry, strictly before any of those
// effects, so a foreign replay parks here instead -- exactly as
// awaitRunScope already parks a foreign row's own first execution, via
// a freshly registered stepExecution so Cancel/Close can still find and
// interrupt it (the one RunAsStep's own stepCtx, already unregistered
// by endStepExec by the time this runs, no longer can). A no-op
// whenever e.runScope agrees or is unset -- the one already-tested
// same-run gated waitingApproval path -- so this never changes behavior
// there, and never gives DBOS's own replay a reason to diverge, since
// e.runScope is fixed for this Engine instance's whole lifetime.
func (e *Engine) enforceRunScopeAfterStep(attemptID, runID string) error {
	if e.runScope == "" || runID == e.runScope {
		return nil
	}
	ctx, se := e.ensureStepExec(attemptID)
	defer e.endStepExec(attemptID, se)
	return e.awaitRunScope(ctx, attemptID)
}

// awaitAdmissionIfUnproven guards runAttempt's decision points: a no-op unless managed and unadmitted.
func (e *Engine) awaitAdmissionIfUnproven(attemptID, runID string) error {
	managed, err := e.isAttemptManagedNow(attemptID)
	if err != nil || !managed || e.isAttemptAdmittedNow(attemptID) {
		return err
	}
	return e.parkForAdmission(runID, attemptID)
}

func (e *Engine) loadAttemptRow(ctx context.Context, attemptID string) (attemptRow, error) {
	row := attemptRow{AttemptID: attemptID}
	err := e.db.QueryRowContext(ctx,
		`SELECT run_id, gate, base_commit, work_dir, decided, decision_approver, decision_approved, delivered, managed, generation FROM engine_attempts WHERE attempt_id = ?`, attemptID,
	).Scan(&row.RunID, &row.Gate, &row.BaseCommit, &row.WorkDir, &row.Decided, &row.DecisionApprover, &row.DecisionApproved, &row.Delivered, &row.Managed, &row.Generation)
	if err != nil {
		if isNoRows(err) {
			return attemptRow{}, err
		}
		return attemptRow{}, fmt.Errorf("engine: load attempt %s: %w", attemptID, err)
	}
	return row, nil
}

// markDecisionDelivered records that attemptID's reserved decision has
// actually been handed to dbos.Send successfully, separately from the
// reservation itself (reserveDecision) — see attemptRow.Delivered (fix
// round 4 pass 2, issue 3).
func (e *Engine) markDecisionDelivered(ctx context.Context, attemptID string) error {
	_, err := e.db.ExecContext(ctx,
		`UPDATE engine_attempts SET delivered = 1 WHERE attempt_id = ?`, attemptID,
	)
	if err != nil {
		return fmt.Errorf("engine: mark decision delivered for attempt %s: %w", attemptID, err)
	}
	return nil
}

// reserveDecision atomically records approver/approved as attemptID's
// one decision, but only if no decision has been reserved for it yet.
// The single conditional UPDATE is its own SQLite transaction,
// serialized by the database against any concurrent reserveDecision for
// the same row: that is what makes two racing Sends for the same
// attempt -- identical or conflicting -- resolve to exactly one winner
// (fix round 4, issue 3), rather than both independently reading
// Decided=false from a stale snapshot and both calling dbos.Send with
// different decisions. ok is false if another call already reserved
// first (including this exact same decision, racing itself); the
// caller must reread the row with loadAttemptRow to learn what won.
func (e *Engine) reserveDecision(ctx context.Context, attemptID, approver string, approved bool) (ok bool, err error) {
	result, err := e.db.ExecContext(ctx,
		`UPDATE engine_attempts SET decided = 1, decision_approver = ?, decision_approved = ? WHERE attempt_id = ? AND decided = 0`,
		approver, approved, attemptID,
	)
	if err != nil {
		return false, fmt.Errorf("engine: reserve decision for attempt %s: %w", attemptID, err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("engine: reserve decision for attempt %s: %w", attemptID, err)
	}
	return n == 1, nil
}

func (e *Engine) listAttempts(ctx context.Context) ([]attemptRow, error) {
	rows, err := e.db.QueryContext(ctx, `SELECT attempt_id, run_id, gate, base_commit, work_dir, decided, decision_approver, decision_approved, delivered, managed, generation FROM engine_attempts`)
	if err != nil {
		return nil, fmt.Errorf("engine: list attempts: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []attemptRow
	for rows.Next() {
		var row attemptRow
		if err := rows.Scan(&row.AttemptID, &row.RunID, &row.Gate, &row.BaseCommit, &row.WorkDir, &row.Decided, &row.DecisionApprover, &row.DecisionApproved, &row.Delivered, &row.Managed, &row.Generation); err != nil {
			return nil, fmt.Errorf("engine: scan attempt row: %w", err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("engine: list attempts: %w", err)
	}
	return out, nil
}

// runAttempt is this package's one registered DBOS workflow function. It
// runs on DBOS's own internal goroutine for a fresh Start, and is re-run
// from its last checkpoint by Launch() on every attempt still PENDING
// when this process's Recover (or a later WaitForEvent) runs — including
// in a process that never called Start for this attempt itself, since
// everything runAttempt needs beyond input.AttemptID is loaded fresh from
// this package's own attemptRow bookkeeping, not from in-memory state.
func (e *Engine) runAttempt(ctx tdbos.Context, input attemptInput) (attemptResult, error) {
	defer e.signalWaiter(input.AttemptID, waitSignal{})

	row, err := e.loadAttemptRow(context.Background(), input.AttemptID)
	if err != nil {
		if isNoRows(err) {
			// finishRun already deleted this attempt's bookkeeping row on
			// an earlier execution that reached a terminal state (the
			// documented atomicity gap, AC9: that execution's own result
			// may not have been durably checkpointed by DBOS before a
			// crash, so Launch() replays this function again). There is
			// nothing left to do.
			return attemptResult{Done: true}, nil
		}
		return attemptResult{}, fmt.Errorf("engine: workflow for attempt %s: %w", input.AttemptID, err)
	}

	// stepCtx/se are established BEFORE calling RunAsStep, not inside its
	// closure, and attached to (never replacing) whatever record a
	// dispatching caller already pre-registered for this attempt moments
	// earlier (preregisterStepExec/ensureStepExec) -- so AwaitStepExecutionDone
	// and Cancel see one continuous record spanning dispatch through to
	// this step's own completion, never a gap in which no record exists
	// at all (pass 2 review, blocker 3). RunAsStep's own ctx parameter is
	// tied to the DBOS workflow's context, not to this per-step
	// cancellation this package controls directly (fix round 4, issue
	// 2); stepCtx is what Cancel cancels independently.
	//
	// endStepExec runs only after RunAsStep itself has returned --
	// never deferred from inside its closure -- so the done signal it
	// sends never fires before DBOS's own durable checkpoint write for
	// this step (which RunAsStep performs internally, after the closure
	// returns but before RunAsStep itself does) is actually complete
	// (pass 2 review, blocker 3: a caller reacting to done by closing
	// this Engine must never land in the gap between "done signalled"
	// and "actually safe to interrupt"). Step index is call order;
	// managed is checked fresh inside instead.
	stepCtx, se := e.ensureStepExec(input.AttemptID)
	result, err := tdbos.RunAsStep(ctx, func(context.Context) (core.StepResult, error) {
		if e.preStepHook != nil {
			e.preStepHook(input.AttemptID)
		}
		if e.runScope != "" && row.RunID != e.runScope {
			// Foreign row (pass 3 review, blocker 2 continuation): never
			// reached for a managed row admission would otherwise have
			// parked anyway, and the only gate an unmanaged/legacy row
			// has at all -- checked here, before e.runStep, never after.
			if err := e.awaitRunScope(stepCtx, input.AttemptID); err != nil {
				return core.StepResult{}, err
			}
		}
		if managed, merr := e.isAttemptManagedNow(input.AttemptID); merr != nil {
			return core.StepResult{}, merr
		} else if managed && !e.isAttemptAdmittedNow(input.AttemptID) {
			if err := e.awaitAdmission(stepCtx, row.RunID, input.AttemptID); err != nil {
				return core.StepResult{}, err
			}
		}
		// Only from here on is this attempt's own real, side-effecting
		// work actually starting -- AwaitStepExecutionDone's one signal
		// for what is worth blocking a caller's own Close on; a step
		// still parked above, awaiting an admission that may legitimately
		// never come, is never marked executing.
		e.markStepExecuting(input.AttemptID)
		return e.runStep(stepCtx, row)
	})
	e.endStepExec(input.AttemptID, se)
	if err != nil {
		return attemptResult{}, err
	}

	// Re-enforced here, not only inside the closure above: see
	// enforceRunScopeAfterStep (pass 4 review, finding 1).
	if err := e.enforceRunScopeAfterStep(input.AttemptID, row.RunID); err != nil {
		return attemptResult{}, err
	}

	if result.Status != core.StepSucceeded {
		if err := e.awaitAdmissionIfUnproven(input.AttemptID, row.RunID); err != nil {
			return attemptResult{}, err
		}
		if err := e.finishRun(context.Background(), row, core.RunFailed); err != nil {
			return attemptResult{}, err
		}
		return attemptResult{Done: true}, nil
	}

	if row.Gate == "" {
		if err := e.awaitAdmissionIfUnproven(input.AttemptID, row.RunID); err != nil {
			return attemptResult{}, err
		}
		if err := e.finishRun(context.Background(), row, core.RunSucceeded); err != nil {
			return attemptResult{}, err
		}
		return attemptResult{Done: true}, nil
	}

	// Not a bare ensureState: the run may still be in RunNeedsReconcile here.
	if err := e.ensureWaitingApproval(context.Background(), row.RunID); err != nil {
		return attemptResult{}, err
	}
	e.signalWaiter(input.AttemptID, waitSignal{waitingApproval: true})

	decision, err := tdbos.Recv[approvalDecision](ctx, approvalTopic, approvalRecvTimeout)
	if err != nil {
		return attemptResult{}, err
	}

	if err := e.awaitAdmissionIfUnproven(input.AttemptID, row.RunID); err != nil {
		return attemptResult{}, err
	}

	final := core.RunSucceeded
	if !decision.Approved {
		final = core.RunFailed
	}
	if err := e.recordApprovalAndFinish(context.Background(), row, decision, final); err != nil {
		return attemptResult{}, err
	}
	return attemptResult{Done: true}, nil
}

// runStep runs row's one step: resetting its worktree to the recorded
// base commit first, if a real git worktree is there to reset (a fake
// Executor's plain temp-dir WorkDir in a unit test never is), then
// calling core.Executor.Run and recording the resulting core.StepResult
// via store.RecordCheckAttempt in the same durable step — matching the
// design's "step result and Store write happen inside the same
// RunAsStep closure" mapping, so a replay never re-runs the step without
// also re-recording (idempotently) the check it produced.
func (e *Engine) runStep(ctx context.Context, row attemptRow) (core.StepResult, error) {
	if err := os.MkdirAll(row.WorkDir, 0o750); err != nil { //nolint:gosec // row.WorkDir is this package's own recorded worktree path, never external input
		return core.StepResult{}, fmt.Errorf("engine: prepare worktree %s: %w", row.WorkDir, err)
	}
	if isGitWorktree(row.WorkDir) {
		if err := resetWorktreeTo(row.WorkDir, row.BaseCommit); err != nil {
			return core.StepResult{}, err
		}
	}

	started := time.Now().UTC()
	result, err := e.exec.Run(ctx, core.StepInput{
		Kind:       core.StepRunAgent,
		WorkDir:    row.WorkDir,
		Transcript: nil,
		RunID:      row.RunID,
		StepID:     runAgentCheckName,
		AttemptID:  row.AttemptID,
	})
	if err != nil {
		return core.StepResult{}, err
	}

	check := core.CheckAttempt{
		Name:      runAgentCheckName,
		Attempt:   core.AttemptID(row.AttemptID),
		Passed:    result.Status == core.StepSucceeded,
		StartedAt: started,
		EndedAt:   time.Now().UTC(),
	}
	if err := e.store.WithTx(context.Background(), func(tx core.StoreTx) error {
		return tx.RecordCheckAttempt(context.Background(), row.RunID, check)
	}); err != nil {
		return core.StepResult{}, err
	}
	return result, nil
}

// ensureViaRunning moves runID to to, routing through RunRunning first
// when needed (core's table allows no other move out of RunNeedsReconcile).
func (e *Engine) ensureViaRunning(ctx context.Context, runID string, to core.RunState) error {
	run, err := e.getRun(ctx, runID)
	if err != nil {
		return err
	}
	if run.State.IsTerminal() {
		return nil
	}
	if run.State != core.RunRunning && run.State != to {
		if err := e.ensureState(ctx, runID, core.RunRunning); err != nil {
			return err
		}
	}
	return e.ensureState(ctx, runID, to)
}

// finishRun moves row's run to its terminal state; the row is kept, not deleted.
func (e *Engine) finishRun(ctx context.Context, row attemptRow, to core.RunState) error {
	return e.ensureViaRunning(ctx, row.RunID, to)
}

// ensureWaitingApproval lets a managed attempt resuming from RunNeedsReconcile reach it legally, not DBOS ERROR.
func (e *Engine) ensureWaitingApproval(ctx context.Context, runID string) error {
	return e.ensureViaRunning(ctx, runID, core.RunWaitingApproval)
}

// recordApprovalAndFinish records the delivered decision as a counted
// check (RecordCheckAttempt overwrites by (Name, Attempt), so
// redelivery of the identical decision never double-counts it) — the
// decision itself is already durably reserved in this package's own
// bookkeeping by the time Recv ever returns it (Send's reserveDecision
// call, fix round 4 issue 3, always runs before dbos.Send) — then moves
// the run back to RunRunning (the only state RunWaitingApproval may
// transition to before a terminal state) and on to its terminal state.
// If the run is already terminal — an earlier execution of this same
// decision already finished it, and only its own DBOS checkpoint never
// landed before a crash (the documented atomicity gap, AC9) — no
// further state transition is attempted.
func (e *Engine) recordApprovalAndFinish(ctx context.Context, row attemptRow, decision approvalDecision, to core.RunState) error {
	check := core.CheckAttempt{
		Name:      "approval:" + decision.Gate,
		Attempt:   core.AttemptID(row.AttemptID),
		Passed:    decision.Approved,
		StartedAt: time.Now().UTC(),
		EndedAt:   time.Now().UTC(),
	}
	if err := e.store.WithTx(ctx, func(tx core.StoreTx) error {
		return tx.RecordCheckAttempt(ctx, row.RunID, check)
	}); err != nil {
		return err
	}

	run, err := e.getRun(ctx, row.RunID)
	if err != nil {
		return err
	}
	if run.State.IsTerminal() {
		return nil
	}

	if err := e.ensureState(ctx, row.RunID, core.RunRunning); err != nil {
		return err
	}
	return e.finishRun(ctx, row, to)
}

// reportIfTerminal checks attemptID's current DBOS status and reports
// whether it is one of the three terminal states.
func (e *Engine) reportIfTerminal(attemptID string) (bool, error) {
	handle, err := tdbos.RetrieveWorkflow[attemptResult](e.ctx, attemptID)
	if err != nil {
		return false, err
	}
	st, err := handle.GetStatus()
	if err != nil {
		return false, err
	}
	switch st.Status {
	case tdbos.WorkflowStatusSuccess, tdbos.WorkflowStatusError, tdbos.WorkflowStatusCancelled:
		return true, nil
	default:
		return false, nil
	}
}

// awaitTerminal polls reportIfTerminal briefly for DBOS's own bookkeeping
// to catch up with a workflow this process just watched finish, rather
// than assuming it already has the instant the workflow function
// returned.
func (e *Engine) awaitTerminal(attemptID string) error {
	deadline := time.Now().Add(2 * time.Second)
	for {
		done, err := e.reportIfTerminal(attemptID)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("engine: workflow %s did not reach a terminal status after completing", attemptID)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
