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
	"time"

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
	attempts, err := p.attempts(ctx, runID)
	if err != nil {
		return err
	}
	if run.State == core.RunNeedsReconcile {
		// A run can land here either via the engine's own admission
		// guard (Factory #100 Gate 2) or via this function's own legacy
		// sweep below, on an earlier call -- and either way, an earlier
		// attempt's own unverified or still-live evidence must block
		// this call from ever reaching reconcileManagedEngine's own
		// admit-and-resume, exactly as it already blocks the legacy
		// sweep below (forcedWithoutSignal): never skipped merely
		// because the run already carries this state. A blocked run
		// stays needs_reconcile untouched -- no further signal or reset
		// written, nothing here for reconcileManagedEngine to safely
		// resume.
		blocked, err := p.anyGovernedAttemptForcesReconcile(ctx, runID, attempts)
		if err != nil {
			return err
		}
		if blocked {
			return nil
		}
		return p.reconcileManagedEngine(ctx, load, runID)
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

	if forcedWithoutSignal {
		// An earlier attempt's own cleanup is still unproven, or some
		// attempt's own recorded progress is untrustworthy: this must
		// block every further action on this run -- including the
		// legacy stale-identity sweep below (a real, live-process-
		// affecting side effect: it signals and stops processes) and
		// the stepResetDone early exit that used to run before either
		// check ever did -- never only gating the final state
		// transition after both have already run. Never attribute the
		// cause to currentAttempt's own record: it is left exactly as
		// it was, with no reason or status signal written to it, only
		// the run itself moved to needs_reconcile.
		return p.parkNeedsReconcileNoSignal(ctx, runID)
	}
	if current.Status == stepResetDone {
		return nil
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
	if run.State == core.RunBlocked {
		return nil
	}
	if currentAttempt == "" {
		// Start's own durable managed bind (bindManagedAttempt, Gate 2)
		// can land before this attempt's own executor ever writes its
		// first interruptedStep -- a crash in that narrow window leaves
		// no step file for the sweep above to find, but the engine
		// already has a durable, resumable workflow for it.
		// forcedWithoutSignal (checked above) already blocked this call
		// when any attempt's own evidence was unverified; otherwise,
		// route through the same engine-managed recovery
		// reconcileManagedEngine already provides for a needs_reconcile
		// run -- a safe no-op when nothing ownership-governed exists for
		// this run at all, never a silent stranding of a durably-started
		// but never-stepped attempt.
		return p.reconcileManagedEngine(ctx, load, runID)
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
			if hasOldRecord {
				// The old (pre-c794d75) layout kept exactly one record
				// for the attempt's own most recent launch, overwritten
				// by each new one -- it carries no memory of any earlier
				// launch. A verified ReplaySafe there (above) is
				// demonstrable proof for at most that one launch, never
				// for several distinct stages' own run_agent launches at
				// once: never assume one record proves multiple. Safe
				// only when this attempt's own progress proves at most
				// one run_agent launch was ever reached.
				return len(required) > 1, nil
			}
			// No evidence in either shape: safe only if nothing this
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

// attemptReachedStepIDs loads attempt's own last recorded interrupted
// step (never any other attempt's) and derives the run_agent launch IDs
// its own progress proves it must have reached, exactly as Recover's own
// sweep loop above does per attempt. ok is false only for untrustworthy
// progress (reachedRunAgentStepIDs' own contract); the caller must then
// fail closed rather than treat reached as empty-and-satisfied. No step
// record at all (os.ErrNotExist) is "nothing to derive", the same
// pre-Gate-2 legacy case reachedRunAgentStepIDs itself returns for an
// empty StepID.
func attemptReachedStepIDs(home, runID, attempt string) (reached []string, ok bool, err error) {
	step, readErr := readStep(home, runID, attempt)
	if readErr != nil {
		if errors.Is(readErr, os.ErrNotExist) {
			return nil, true, nil
		}
		return nil, false, readErr
	}
	reached, ok = reachedRunAgentStepIDs(step.StepID, step.Kind)
	return reached, ok, nil
}

// anyGovernedAttemptForcesReconcile reports whether any of attempts with
// ownership evidence fails verifyCurrentAttemptOwnership, deriving each
// attempt's own required run_agent launch evidence from its own recorded
// progress exactly as Recover's main sweep does (attemptReachedStepIDs).
// Untrustworthy progress also forces reconciliation (fail closed), same
// as the main sweep's own forcedWithoutSignal. Used by Recover's own
// RunNeedsReconcile branch so an earlier, unverified or still-live
// attempt blocks reconcileManagedEngine's admit-and-resume exactly as it
// already blocks the legacy sweep for a run not yet in this state.
func (p *Pipeline) anyGovernedAttemptForcesReconcile(ctx context.Context, runID string, attempts []string) (bool, error) {
	for _, attempt := range attempts {
		if _, statErr := os.Stat(ownership.AttemptDir(p.options.Home, attempt)); statErr != nil {
			continue
		}
		reached, ok, err := attemptReachedStepIDs(p.options.Home, runID, attempt)
		if err != nil {
			return false, err
		}
		if !ok {
			return true, nil
		}
		forced, err := verifyCurrentAttemptOwnership(ctx, p.options.Home, attempt, reached)
		if err != nil {
			return false, err
		}
		if forced {
			return true, nil
		}
	}
	return false, nil
}

// parkNeedsReconcileNoSignal moves runID to RunNeedsReconcile (via
// RunRunning first when still Queued or WaitingApproval, core's state
// table allowing no direct move from either), with no reason or status
// signal written to any attempt's step record. Used whenever unverified,
// untrustworthy or still-live ownership evidence must block replay
// without attributing the cause to any particular attempt. A no-op if
// the run already carries this state.
func (p *Pipeline) parkNeedsReconcileNoSignal(ctx context.Context, runID string) error {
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

// crossRunRecoveryAdmissionCheck builds a WithRecoveryAdmissionCheck
// closure scoped to runID, shared by every production caller that opens
// its own Engine against this package's shared onrise.db (Pipeline.Run,
// for a fresh Start, and reconcileManagedEngine, for recovery): it
// admits attemptID only once attemptID's own real run (read fresh from
// the Store's attempts table, never the caller's own runID in scope) is
// confirmed to be runID and its own reached run_agent evidence verifies
// replay-safe. An attempt unknown to the Store, or genuinely belonging
// to a different run, is left exactly as it is -- deferred, never
// admitted through this engine -- matching WithRunScope's own
// production step guard so both ever agree on which run this Engine
// instance is actually allowed to resume (pass 3 review, blocker 1 and
// blocker 2 continuation). eng is read through a pointer so the caller
// can pass it before engine.Open itself returns, the same pattern this
// closure's own call site already used.
func (p *Pipeline) crossRunRecoveryAdmissionCheck(runID string, eng **engine.Engine) func(ctx context.Context, attemptID string) error {
	return func(ctx context.Context, attemptID string) error {
		attemptRunID, rerr := p.attemptRunID(ctx, attemptID)
		if rerr != nil {
			if errors.Is(rerr, sql.ErrNoRows) {
				return nil
			}
			return rerr
		}
		if attemptRunID != runID {
			return nil
		}
		reached, ok, err := attemptReachedStepIDs(p.options.Home, attemptRunID, attemptID)
		if err != nil {
			return err
		}
		if !ok {
			return nil
		}
		return p.ReconcileManagedAdmission(ctx, *eng, attemptID, reached)
	}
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
	// acquireRecoveryGate (pass 5 review, blocker 1) serializes this
	// call against every other reconcileManagedEngine call sharing
	// runID: a second Recover arriving while an earlier call's own
	// Engine is still active -- genuinely mid-step past
	// recoveryStepAwaitBound's own ceiling, its eng.Close handed off to
	// the detached goroutine below instead of having already run --
	// must block here rather than open a second, competing Engine for
	// the same attempt before the first one actually closes and proves
	// (via that Engine's own durable checkpoint) what, if anything, it
	// actually reached. Released exactly once below, synchronously if
	// this call's own eng.Close already ran, or by that same detached
	// goroutine once it does.
	if err := p.acquireRecoveryGate(ctx, runID); err != nil {
		return err
	}
	gateReleased := false
	releaseGate := func() {
		if !gateReleased {
			gateReleased = true
			p.releaseRecoveryGate(runID)
		}
	}

	attempts, err := p.attempts(ctx, runID)
	if err != nil {
		releaseGate()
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
		releaseGate()
		return nil
	}

	var eng *engine.Engine
	exec := &compositeExecutor{options: p.options, factory: load.Factory, runID: runID, attempt: core.Attempt{ID: core.AttemptID(attemptID)}}
	eng, err = engine.Open(ctx, p.options.Home, p.options.Store, exec,
		engine.WithManagedGenerationProvider(func(_ context.Context, _ string, attempt core.Attempt) (uint64, bool, error) {
			return ownership.ReserveGeneration(p.options.Home, string(attempt.ID))
		}),
		// WithRunScope is this call's own production step guard
		// (pass 3 review, blocker 2 continuation): this Engine's one-time
		// Launch, and its own Recover loop below, both sweep EVERY row
		// sharing this home's onrise.db, not only attempts belonging to
		// runID -- and a legacy/unmanaged row has no admission gate at
		// all protecting it the way crossRunRecoveryAdmissionCheck below
		// protects a managed one. Never executed under this call's own
		// runID-scoped exec/factory unless its own row.RunID agrees.
		engine.WithRunScope(runID),
		engine.WithRecoveryAdmissionCheck(p.crossRunRecoveryAdmissionCheck(runID, &eng)),
	)
	if err != nil {
		releaseGate()
		return fmt.Errorf("pipeline: open engine for recovery: %w", err)
	}
	// closeOwned is false once this call hands eng's Close off to the
	// detached goroutine below (recoveryStepAwaitBound's own ceiling
	// elapsed while the step was still genuinely executing): that
	// goroutine, not this defer, becomes the one place Close (and this
	// run's own recovery gate release) ever runs for this eng, so
	// neither is ever run twice and neither is ever run early.
	closeOwned := true
	defer func() {
		if closeOwned {
			_ = eng.Close()
			releaseGate()
		}
	}()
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
	if err := eng.WaitForEvent(ctx, runID, attemptID); err != nil {
		// Either WaitForEvent's own short internal bound elapsed, or ctx
		// itself (the caller's own, not an Engine.Cancel call) was
		// cancelled or hit its deadline while still waiting -- neither is
		// itself a failure of recovery: the attempt can legitimately
		// still be parked, or its step still genuinely executing, when
		// the caller stops waiting for whatever reason of its own (pass
		// 3 review, blocker 3). Only some other, unexpected error fails
		// this call closed without ever safely waiting below.
		notYetSettled := errors.Is(err, engine.ErrWaitForEventTimeout) ||
			errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
		if !notYetSettled {
			return err
		}
		// This attempt's one step may still be actively executing in the
		// background goroutine Recover's own Launch started. The deferred
		// Close above must never run while that is true: it would shut
		// down the underlying DBOS context mid-step, and since an
		// interrupted step's result is never checkpointed, the next
		// recovery's own Launch would then replay (duplicate) it instead
		// of resuming past it -- true whether WaitForEvent gave up because
		// of its own short bound or because ctx itself was cancelled.
		// Deliberately NOT ctx: when ctx is what just returned
		// Canceled/DeadlineExceeded above, reusing it here would make
		// AwaitStepExecutionDone's own ctx.Done() select branch fire
		// immediately instead of actually waiting for the step to reach a
		// safe, durably-checkpointed stopping point -- recreating the
		// exact premature-Close/duplicate-replay gap this call exists to
		// close. Bounded (never an indefinite hang) by a fixed, generous
		// ceiling instead.
		awaitCtx, cancel := context.WithTimeout(context.Background(), recoveryStepAwaitBound)
		defer cancel()
		if awaitErr := eng.AwaitStepExecutionDone(awaitCtx, attemptID); awaitErr != nil {
			// recoveryStepAwaitBound's own ceiling elapsed, but that
			// alone never proves the step itself is done -- a real step
			// may legitimately still be running past it. Returning
			// awaitErr here (the old behaviour) would still run the
			// defer above and Close while it is: an interrupted step's
			// result is never checkpointed, so the next recovery would
			// replay (duplicate) it instead of resuming past it -- the
			// exact bug the ceiling exists to bound, just past a longer
			// horizon (pass 4 review, finding 2). Raising the ceiling
			// again would only move that horizon, not remove it, so
			// instead this call now returns without ever closing eng
			// itself, and hands Close off to a goroutine that waits
			// however long the step actually needs -- unbounded, since
			// no bound here can ever be safe -- and closes only once
			// AwaitStepExecutionDone's own done-channel genuinely
			// confirms it: a detached, one-shot wait that always
			// terminates (a step always eventually returns, successful
			// or not) and runs exactly once, never left to race the
			// defer above.
			closeOwned = false
			// recoveryWG.Add, synchronously here rather than inside the
			// goroutine, is what makes Close's own recoveryWG.Wait never
			// race a goroutine that has been scheduled but has not yet
			// reached its own Add (pass 5 review, blocker 2: a finite,
			// explicitly joinable lifecycle, never an untracked one).
			p.recoveryWG.Add(1)
			go func() { //nolint:gosec // deliberately context.Background(), not ctx: ctx may already be done, and this wait must outlive this call's own return
				defer p.recoveryWG.Done()
				_ = eng.AwaitStepExecutionDone(context.Background(), attemptID)
				_ = eng.Close()
				// Only now -- after eng itself has actually closed, never
				// before -- does this run's own recovery gate (pass 5
				// review, blocker 1) admit a next reconcileManagedEngine
				// call for runID.
				releaseGate()
				if p.onDeferredRecoveryCloseForTest != nil {
					p.onDeferredRecoveryCloseForTest()
				}
			}()
		}
		if !errors.Is(err, engine.ErrWaitForEventTimeout) {
			// A genuine ctx cancellation, now safely past any active step:
			// still propagate it, so the caller learns its own ctx (never
			// an unresolved admission verdict, which WaitForEventTimeout
			// alone already covers) is why this call stopped waiting.
			return err
		}
	}
	return nil
}

// recoveryStepAwaitBound caps how long reconcileManagedEngine ever waits,
// after its caller's own ctx is already done, for an actively executing
// step to reach a safe, durably-checkpointed stopping point before this
// call's deferred Close runs -- generous for any real step, but never an
// indefinite hang (pass 3 review, blocker 3: "no hangs").
// A var, not a const, solely so a test can shrink it (restoring it
// after) to exercise genuine expiry deterministically and fast, rather
// than for 30 real seconds.
var recoveryStepAwaitBound = 30 * time.Second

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

// attemptRunID reads the run ID core.Store's own "attempts" table
// recorded for attemptID -- the one, authoritative answer to "which run
// does this attempt actually belong to", independent of whatever run ID
// a particular caller (e.g. reconcileManagedEngine, verifying evidence
// for an attempt Launch's own sweep handed it that may belong to a
// different run entirely) happens to have in scope (pass 2 review,
// blocker 2). sql.ErrNoRows propagates unwrapped so a caller can tell
// "no such attempt at all" apart from every other error.
func (p *Pipeline) attemptRunID(ctx context.Context, attemptID string) (string, error) {
	dbURL := url.URL{Scheme: "file", Path: filepath.Join(p.options.Home, "onrise.db"), RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", dbURL.String())
	if err != nil {
		return "", err
	}
	defer func() { _ = db.Close() }()
	var runID string
	if err := db.QueryRowContext(ctx, "SELECT run_id FROM attempts WHERE id = ?", attemptID).Scan(&runID); err != nil {
		return "", err
	}
	return runID, nil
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
