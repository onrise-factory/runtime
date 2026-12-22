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
	"strings"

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
	if run.State.IsTerminal() {
		return nil
	}
	if run.State == core.RunNeedsReconcile {
		return p.reconcileManagedEngine(ctx, load, runID)
	}
	attempts, err := p.attempts(ctx, runID)
	if err != nil {
		return err
	}
	steps := make(map[string]interruptedStep, len(attempts))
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
		steps[attempt] = step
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
	// checks every shape that evidence can take; an attempt with none of
	// those shapes keeps using only the legacy sweep below, unchanged.
	// Every governed attempt is verified here, not only currentAttempt:
	// an earlier attempt's own unproven cleanup must block a later
	// attempt's reset/replay exactly as the current attempt's own would,
	// before either ever happens (pass 2 review, blocker 3).
	ownershipForced := false
	forcedWithoutSignal := false
	currentGoverned := false
	for _, attempt := range attempts {
		if _, statErr := os.Stat(ownership.AttemptDir(p.options.Home, attempt)); statErr != nil {
			continue // no ownership evidence: the legacy sweep below handles this attempt
		}
		if attempt == currentAttempt {
			currentGoverned = true
		}
		// reachedRunAgentStepIDs derives, from this attempt's own last
		// known step alone, every run_agent launch its own progress
		// proves it must already have reached durable evidence for --
		// never merely which launch directories happen to remain (pass
		// 3 review): a non-agent current step (e.g. commit) still
		// requires its own stage's run_agent evidence, and this is
		// computed per attempt, guarding an earlier attempt exactly as
		// the current one. A StepID that fails its own sanity check
		// (pass 4 review) is untrustworthy progress, not merely an
		// unreached stage: it forces reconciliation directly, without
		// ever deriving a (possibly empty, possibly unbounded) required
		// set from it, and without aborting Recover for this run's
		// other attempts.
		var reached []string
		if step, ok := steps[attempt]; ok {
			var valid bool
			reached, valid = reachedRunAgentStepIDs(step.StepID, step.Kind)
			if !valid {
				// Untrustworthy progress is never attributed to
				// currentAttempt's own record either, even when it is
				// the one carrying it: no reason or status signal is
				// written for it, exactly like an earlier attempt's own
				// unverified cleanup.
				forcedWithoutSignal = true
				continue
			}
		}
		forced, err := verifyCurrentAttemptOwnership(ctx, p.options.Home, attempt, reached)
		if err != nil {
			return err
		}
		if !forced {
			continue
		}
		if attempt == currentAttempt {
			ownershipForced = true
		} else {
			forcedWithoutSignal = true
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
	if forcedWithoutSignal {
		// An earlier attempt's own cleanup is still unproven, or some
		// attempt's own recorded progress is untrustworthy: never reset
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
	if currentGoverned {
		engineManaged, err := p.attemptIsEngineManaged(ctx, currentAttempt)
		if err != nil {
			return err
		}
		if engineManaged {
			// A governed currentAttempt the engine itself bound is real
			// re-execution is the engine's own DBOS-checkpointed workflow,
			// never the legacy StepReplaySafe worktree-reset below: that
			// path discards real progress a managed attempt's own engine
			// already durably tracks, and cannot resume a step the engine
			// itself must replay. This is the realistic crash shape --
			// admitted, genuinely mid-step, the run never reached
			// needs_reconcile at all -- not only the already-parked one
			// reconcileManagedEngine's own needs_reconcile branch above
			// already covers. reconcileManagedEngine's own ownership
			// re-verification (ReconcileManagedAdmission) is what keeps a
			// genuinely still-active leader from ever being given a
			// second, competing execution here, exactly as it already
			// does for the needs_reconcile path. An attempt with ownership
			// evidence but no engine_attempts row at all was never given
			// that chance -- falls through to the legacy sweep below
			// unchanged, same as before this check existed.
			return p.reconcileManagedEngine(ctx, load, runID)
		}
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
// attempt's own ownership evidence can take: the pre-c794d75 layout's
// single record directly at AttemptDir (an attempt launched by that
// binary, recovered by this one), and every launch under LaunchesSubdir,
// not only the ones reachedStepIDs names -- an older step written before
// StepID existed has none, and even a reached one can be missing or
// altered relative to what evidence actually recorded. Any launch not
// itself provable ReplaySafe forces reconciliation; so does a reached
// StepID naming a launch evidence does not contain at all -- whether
// there is no launch evidence whatsoever or merely that one entry is
// missing from otherwise-present evidence (pass 3 review): a durably
// reached run_agent step is never satisfied merely by the absence of
// anything to check. No evidence in either shape and nothing reached
// leaves the legacy numeric sweep below to handle it, unchanged.
func verifyCurrentAttemptOwnership(ctx context.Context, home, attempt string, reachedStepIDs []string) (forced bool, err error) {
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

	required := make(map[string]bool, len(reachedStepIDs))
	for _, stepID := range reachedStepIDs {
		id, err := ownership.LaunchID(attempt, stepID)
		if err != nil {
			return false, err
		}
		required[id] = false
	}

	launchesDir := filepath.Join(attemptDir, ownership.LaunchesSubdir)
	entries, readErr := os.ReadDir(launchesDir)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			// No launch evidence at all: safe only if nothing this
			// attempt's own progress says it must have reached either
			// -- never relying solely on there being nothing to list.
			return len(required) != 0, nil
		}
		return false, readErr
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if _, ok := required[entry.Name()]; ok {
			required[entry.Name()] = true
		}
		decision, _ := procs.RecoverManagedAttempt(ctx, filepath.Join(launchesDir, entry.Name()))
		if decision != procs.ReplaySafe {
			return true, nil
		}
	}
	for _, found := range required {
		if !found {
			return true, nil
		}
	}
	return false, nil
}

// maxReachedStage bounds the stage number reachedRunAgentStepIDs ever
// derives a required-launch set from. Real factories have at most a
// handful of stages; this is a generous but fixed ceiling, so a
// corrupted or tampered on-disk StepID claiming an implausibly large
// stage is rejected as invalid progress outright (pass 4 review)
// instead of enumerating, and allocating a slice for, that many
// required launch IDs.
const maxReachedStage = 10_000

// reachedRunAgentStepIDs derives, from stepID and kind alone -- an
// attempt's own last known interrupted step, never from what evidence
// happens to list -- every run_agent StepID ("<stage>/run_agent") the
// attempt's own progress proves it must have reached: compositeExecutor
// runs every stage's steps strictly in order for one attempt (executor.go),
// so stepID's own stage number alone proves every earlier stage's
// run_agent already ran, and stepID's own stage's run_agent too, once
// kind is itself run_agent or comes after it in stageSteps' fixed order.
//
// ok is false, with reached always nil, for a stepID this package does
// not trust enough to derive anything from at all: a stage number that
// is negative, not in canonical decimal form (no sign, no leading
// zeros), fails to parse (including overflow), exceeds maxReachedStage,
// or whose suffix after "/" disagrees with kind -- the step record's own
// two fields are inconsistent, not merely unreached. The caller must
// treat ok==false as untrustworthy progress forcing reconciliation
// directly, never as "nothing reached" (which would wrongly derive an
// empty, vacuously-satisfied required set) and never as an error to
// propagate out of Recover for this run's other attempts.
//
// A pre-Gate-2 record with no StepID returns (nil, true): there is
// nothing to derive, and the legacy "verify only what evidence actually
// lists" behavior is preserved for it unchanged.
func reachedRunAgentStepIDs(stepID string, kind core.StepKind) (reached []string, ok bool) {
	if stepID == "" {
		return nil, true
	}
	stageStr, suffix, cut := strings.Cut(stepID, "/")
	if !cut || suffix != string(kind) {
		return nil, false
	}
	stage, err := strconv.Atoi(stageStr)
	if err != nil || stage < 0 || stage > maxReachedStage || strconv.Itoa(stage) != stageStr {
		return nil, false
	}
	last := stage - 1
	if stepAtOrAfterRunAgent(kind) {
		last = stage
	}
	out := make([]string, 0, last+1)
	for i := 0; i <= last; i++ {
		out = append(out, strconv.Itoa(i)+"/"+string(core.StepRunAgent))
	}
	return out, true
}

// stepAtOrAfterRunAgent reports whether kind comes at or after run_agent
// in stageSteps' fixed per-stage order (executor.go): true for run_agent
// itself and for every step kind that follows it within the same stage.
func stepAtOrAfterRunAgent(kind core.StepKind) bool {
	agentIdx, kindIdx := -1, -1
	for i, k := range stageSteps {
		if k == core.StepRunAgent {
			agentIdx = i
		}
		if k == kind {
			kindIdx = i
		}
	}
	return agentIdx != -1 && kindIdx != -1 && kindIdx >= agentIdx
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
func (p *Pipeline) ReconcileManagedAdmission(ctx context.Context, eng *engine.Engine, attemptID string, reached []string) error {
	forced, err := verifyCurrentAttemptOwnership(ctx, p.options.Home, attemptID, reached)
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

// reconcileManagedEngine is Recover's own automatic activation of
// ReconcileManagedAdmission, for the one case Recover's legacy,
// file-based bookkeeping alone can never resolve: a run already sitting
// at RunNeedsReconcile because the engine itself parked a managed
// attempt awaiting admission (Engine's own awaitAdmission, reached by a
// fresh Start, by Recover's missing-workflow branch, or by DBOS's own
// automatic replay of a mid-flight workflow on Launch), not because
// Recover's own sweep below just flagged it. It finds runID's most
// recent ownership-governed attempt, if any -- an attempt with no
// ownership evidence at all is the legacy sweep's own concern, left
// untouched, exactly the no-op this function replaces -- and opens an
// Engine wired with WithRecoveryAdmissionCheck bound to this same
// package's own ReconcileManagedAdmission, so whichever of those
// re-entries Recover's own call below reaches is admitted automatically
// once independently proven safe, with no caller ever invoking
// AdmitManagedAttempt by hand.
func (p *Pipeline) reconcileManagedEngine(ctx context.Context, load LoadResult, runID string) error {
	attempts, err := p.attempts(ctx, runID)
	if err != nil {
		return err
	}
	var attemptID string
	for i := len(attempts) - 1; i >= 0; i-- {
		if _, statErr := os.Stat(ownership.AttemptDir(p.options.Home, attempts[i])); statErr == nil {
			attemptID = attempts[i]
			break
		}
	}
	if attemptID == "" {
		return nil
	}

	var eng *engine.Engine
	exec := &compositeExecutor{options: p.options, factory: load.Factory, runID: runID, attempt: core.Attempt{ID: core.AttemptID(attemptID)}}
	eng, err = engine.Open(ctx, p.options.Home, p.options.Store, exec,
		engine.WithManagedGenerationProvider(func(_ context.Context, _ string, attempt core.Attempt) (uint64, bool, error) {
			return ownership.ReserveGeneration(p.options.Home, string(attempt.ID))
		}),
		engine.WithRecoveryAdmissionCheck(func(ctx context.Context, attemptID string) error {
			return p.ReconcileManagedAdmission(ctx, eng, attemptID, nil)
		}),
	)
	if err != nil {
		return fmt.Errorf("pipeline: open engine for recovery: %w", err)
	}
	defer func() { _ = eng.Close() }()
	if err := eng.Recover(ctx); err != nil {
		return err
	}
	// Recover's own ensureLaunched kicks off DBOS's replay of this
	// attempt's workflow asynchronously; closing eng before that replay
	// reaches a checkpoint would abandon it mid-flight. WaitForEvent is
	// this package's own documented wait for exactly that event, bounded
	// rather than indefinite; its own timeout is not itself a failure of
	// recovery -- the attempt can legitimately still be parked, e.g. on
	// an unresolved admission verdict -- so only a different error fails
	// this call closed.
	if err := eng.WaitForEvent(ctx, runID, attemptID); err != nil && !errors.Is(err, engine.ErrWaitForEventTimeout) {
		return err
	}
	return nil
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

// attemptIsEngineManaged reports whether attemptID has a row in the
// engine's own engine_attempts bookkeeping with managed=1 -- the real
// signal that the engine, not merely ownership.AttemptDir's presence,
// has ever bound and could durably checkpoint this attempt's execution.
// engine_attempts is created lazily by engine.Open's own migration, so
// a home/store this package's engine side has never opened at all has
// no such table yet: that is "not engine-managed", not an error.
func (p *Pipeline) attemptIsEngineManaged(ctx context.Context, attemptID string) (bool, error) {
	dbURL := url.URL{Scheme: "file", Path: filepath.Join(p.options.Home, "onrise.db"), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", dbURL.String())
	if err != nil {
		return false, err
	}
	defer func() { _ = db.Close() }()
	var managed int
	err = db.QueryRowContext(ctx, "SELECT managed FROM engine_attempts WHERE attempt_id = ?", attemptID).Scan(&managed)
	switch {
	case err == nil:
		return managed != 0, nil
	case errors.Is(err, sql.ErrNoRows):
		return false, nil
	case strings.Contains(err.Error(), "no such table"):
		return false, nil
	default:
		return false, err
	}
}
