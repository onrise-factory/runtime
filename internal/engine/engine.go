// Package engine is the one thin adapter between the runtime's
// engine-neutral internal/core interfaces (core.Store, core.Executor) and
// DBOS Transact Go v1.11.0, the engine P0-10 chose. No package outside
// internal/engine may import dbos-transact-golang, and no shipped package
// may import spike/ (AC8, enforced by deps_test.go): this package is where
// the P0-06 spike's proven DBOS mapping (spike/dbos) is ported into
// production code, driven by core.Store/core.Executor instead of the
// spike's own file-based harness bookkeeping.
package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	tdbos "github.com/dbos-inc/dbos-transact-golang/dbos"
	_ "github.com/dbos-inc/dbos-transact-golang/dbos/driver/sqlite" // registers the "sqlite" database/sql driver name Config.SQLiteSystemDB needs

	"github.com/onrise-factory/runtime/internal/core"
)

// appName is DBOS Config.AppName: required, and must match
// `^[a-z0-9-_]{3,256}$`.
const appName = "onrise-runtime"

// approvalTopic is the Recv/Send topic every attempt's workflow uses. One
// topic is enough: each attempt is its own DBOS workflow ID
// (tdbos.WithWorkflowID(attempt.ID)), so a decision sent to that ID can
// never be mistaken for a different attempt's.
const approvalTopic = "approval"

// approvalRecvTimeout stands in for "no timeout" (dbos.Recv computes its
// deadline as time.Now().Add(timeout), so a literal 0 would expire
// immediately): see spike/dbos/engine.go's identical constant and
// comment, confirmed by reading dbos-transact-golang@v1.11.0's source.
const approvalRecvTimeout = 100 * 365 * 24 * time.Hour

// runAgentCheckName is the core.CheckAttempt.Name recorded for the one
// step this engine runs per attempt.
const runAgentCheckName = "run_agent"

// ErrNoMatchingWait is returned by Send when runID is not currently
// waiting for approval at gate under attemptID — including a run that has
// already been cancelled or reached a terminal state. It never causes the
// run to resume.
var ErrNoMatchingWait = errors.New("engine: no matching wait for this run, gate and attempt")

// ErrManagedProofRequired means bindManagedAttempt got a zero generation: missing proof, fails closed.
var ErrManagedProofRequired = errors.New("engine: managed attempt binding requires a non-zero generation")

// ErrManagedAttemptConflict means engine_attempts already has a row for the given attempt ID.
var ErrManagedAttemptConflict = errors.New("engine: attempt already has an engine_attempts row")

// ErrManagedAttemptUnproven means Send acted on a managed, unadmitted attempt; a restart requires readmission.
var ErrManagedAttemptUnproven = errors.New("engine: managed attempt replay requires an ownership-proof check this package does not yet perform")

// ErrManagedAttemptGenerationMismatch means AdmitManagedAttempt's generation didn't match the attempt's bound one.
var ErrManagedAttemptGenerationMismatch = errors.New("engine: admission generation does not match the attempt's bound generation")

// ErrWaitForEventTimeout means WaitForEvent's own bound elapsed before a
// durable checkpoint arrived -- not itself a failure: the attempt may
// legitimately still be parked (an unresolved admission verdict), so a
// caller recovering on this attempt's behalf treats this one error as
// "not yet settled", never as a reason to fail its own call closed.
var ErrWaitForEventTimeout = errors.New("engine: timed out waiting for a durable checkpoint")

// waitSignal is sent at most twice per attempt, from runAttempt's own
// goroutine: once if the workflow reaches a durable waiting-for-approval
// point, and always (via its deferred signal) once the workflow function
// returns. It is the one thing Start/WaitForEvent need that DBOS's own
// status table does not give them — whether this process's own run of the
// workflow reached the approval wait, or finished before ever getting
// there.
type waitSignal struct {
	waitingApproval bool
}

// Engine implements the runtime's start/durable-step/wait/cancel/recover
// contract over DBOS Transact Go, sharing one SQLite file with the
// caller's core.Store (AC7).
type Engine struct {
	store core.Store
	exec  core.Executor
	home  string

	db      *sql.DB
	ctx     tdbos.Context
	cleanup func()

	launchOnce      sync.Once
	launchErr       error
	prelaunchCheck  func() error
	onLaunchAttempt func()

	// managedGeneration, if set, supplies a durable, externally minted,
	// non-zero generation for one attempt (never invented here:
	// internal/ownership.ReserveGeneration, the same value host's own
	// real launch later reads back), plus fresh: positive proof that
	// THIS call is the one that reserved it, never inferred from the
	// file merely existing or being readable. Start binds Managed and
	// this generation atomically with its own bookkeeping row when set,
	// instead of its legacy write, before dispatching to DBOS -- and,
	// only when fresh is true, admits it immediately, before anything
	// can park waiting on an admission nothing in this process would
	// otherwise ever grant. See WithManagedGenerationProvider.
	managedGeneration func(ctx context.Context, runID string, attempt core.Attempt) (generation uint64, fresh bool, err error)

	// recoveryAdmissionCheck, if set, is called by Recover for every
	// managed attempt it finds not yet admitted in this process, strictly
	// before markNeedsReconcile and strictly before any DBOS dispatch --
	// Factory #100 Gate 2's recovery-path admission, wired automatically
	// into Recover's own flow rather than left as a bridge only a test
	// or operator calls by hand. See WithRecoveryAdmissionCheck.
	recoveryAdmissionCheck func(ctx context.Context, attemptID string) error

	waiters   sync.Map // map[string]chan waitSignal
	stepExecs sync.Map // map[string]*stepExecution

	// admitted holds attempt IDs AdmitManagedAttempt verified, for this
	// process's lifetime only -- never persisted, so a restart starts empty.
	admitted sync.Map

	// workDirFunc computes the worktree directory for one run's attempt.
	// Always e.defaultWorkDir in production; the harness shim overrides
	// it (SetWorkDirForTest) to point this package's own step execution
	// at harness.Env.WorktreeDir instead (fix round 4, issue 4).
	workDirFunc func(runID string) string

	// onIntentRecorded, if set, is called by Start the instant both of
	// its own writes are durably committed, before anything else. Always
	// nil in production; the harness shim sets it (SetIntentRecordedHookForTest)
	// to announce K1 at exactly that moment (fix round 4, issue 4).
	onIntentRecorded func(runID, attemptID string) error

	// preStepHook, if set, is called from inside runAttempt's own
	// RunAsStep closure, before anything else it does -- test-only (pass
	// 2 review, blocker 3), letting a test widen the otherwise
	// microseconds-wide gap between a workflow goroutine actually
	// starting and its own call to markStepExecuting, so
	// AwaitStepExecutionDone's handling of that gap can be exercised
	// deterministically. Always nil in production.
	preStepHook func(attemptID string)

	// runScope, if non-empty, is the one run this Engine instance's own
	// compositeExecutor was actually built to execute (WithRunScope).
	// Launch's own DBOS-level replay, and this package's Recover loop,
	// both sweep EVERY attempt row sharing this home's onrise.db, not
	// only rows belonging to that run -- and, unlike a managed row, an
	// unmanaged (legacy, pre-Gate-2) row has no admission gate at all to
	// stop its real step from ever running (pass 3 review, blocker 2
	// continuation: "foreign LEGACY unmanaged pending row bypasses
	// managed gate, executes under wrong load.Factory on Launch"). A row
	// whose own run_id disagrees with runScope must never reach
	// e.runStep here, managed or not: it is parked instead, exactly as
	// an unresolved admission verdict already is, for its own run's
	// later, correctly-scoped Engine to resume. Empty (the default)
	// leaves every row eligible, unchanged for every existing caller and
	// test that does not opt in.
	runScope string
}

// Option configures an Engine before it can be launched.
type Option func(*Engine)

// WithPrelaunchCheck installs an optional, per-Engine check before DBOS Launch.
// A nil check leaves the existing launch behavior unchanged. A failed check is
// cached by the Engine's launchOnce, so this Engine cannot retry it.
func WithPrelaunchCheck(check func() error) Option {
	return func(e *Engine) { e.prelaunchCheck = check }
}

// WithManagedGenerationProvider installs provider: Factory #100 Gate
// 2's production activation of bindManagedAttempt, previously test-only
// (BindManagedAttemptForTest, no production caller). When set, Start
// calls provider for the attempt it is about to start and binds
// Managed and that generation atomically with its own bookkeeping row
// (bindManagedAttempt), instead of its legacy write, before this
// package ever dispatches to DBOS -- a zero generation (missing proof)
// or any other provider error fails Start closed, strictly before
// ensureLaunched ever runs.
//
// provider must return the attempt's own durable, externally minted
// generation (internal/ownership.ReserveGeneration); it is never minted
// here, so this package and host's own later real launch agree on one
// value without either reinventing the other's minting logic. fresh
// must be positive proof -- from that same reservation call, never
// inferred from a file's mere existence or readability -- that this
// attempt was never authorized before. Start trusts fresh, and only
// fresh, to admit the bind immediately, before ensureRunning,
// ensureLaunched or RunWorkflow ever run: every attempt Start starts
// carries a brand-new AttemptID (core.NewAttemptID, called once per
// attempt before Start), so fresh is normally always true here, and a
// false result (this exact, newly-minted AttemptID collided with
// existing on-disk evidence) is left unadmitted rather than ever
// risking an unproven resume -- the existing per-step admission guard
// then parks it (needs_reconcile, no signal) exactly as it already does
// for any other unadmitted managed attempt, with no new engine code
// needed for that path. A nil provider (the default) leaves Start's
// existing, unmanaged path unchanged.
func WithManagedGenerationProvider(provider func(ctx context.Context, runID string, attempt core.Attempt) (generation uint64, fresh bool, err error)) Option {
	return func(e *Engine) { e.managedGeneration = provider }
}

// WithRecoveryAdmissionCheck installs check: Factory #100 Gate 2's
// production activation of the recovery-path admission seam
// (previously reachable only by a caller invoking AdmitManagedAttempt
// itself, with no production caller). It fires at both places a
// managed, unadmitted attempt can be found parked after a restart:
// Recover's own loop, for an attempt whose workflow was never even
// dispatched to DBOS before a crash, strictly before deciding whether
// to mark it needs_reconcile and strictly before any DBOS dispatch for
// it; and awaitAdmission, for an attempt already mid-flight whose
// workflow DBOS's own Launch replays automatically -- the one place
// that re-entry (and a fresh Start's own park, and Recover's
// redelivery pass) all land, so wiring it there alone covers every
// one of them without duplicating the check at each. check must itself perform
// (or delegate to) independent verification and call AdmitManagedAttempt
// only once that verification proves the attempt replay-safe -- a nil
// result does not by itself mean admitted, since Recover still checks
// isAttemptAdmittedNow afterward and parks exactly as it already does
// when check is nil, if nothing actually admitted it. Only a non-nil
// error -- a genuine failure of verification itself, not merely an
// unresolved verdict -- fails Recover closed. A nil check (the default)
// leaves Recover's existing, unmanaged behavior unchanged.
func WithRecoveryAdmissionCheck(check func(ctx context.Context, attemptID string) error) Option {
	return func(e *Engine) { e.recoveryAdmissionCheck = check }
}

// WithRunScope restricts this Engine instance to ever running a real
// step, managed or unmanaged, only for runID -- see the runScope field
// comment. Every caller sharing one onrise.db across more than one
// run's own Engine instance (Pipeline.Run for a fresh Start, and
// reconcileManagedEngine for recovery) must set this to its own runID,
// so a foreign row Launch's replay or Recover's own sweep happens to
// also touch is parked rather than executed under this instance's own,
// unrelated compositeExecutor/factory. A nil/empty value (the default)
// leaves every row eligible, matching every existing caller and test
// that does not opt in.
func WithRunScope(runID string) Option {
	return func(e *Engine) { e.runScope = runID }
}

// stepExecution tracks one attempt's currently executing step, so Cancel
// can interrupt it: cancel stops core.Executor.Run's context, and done
// closes once runStep has actually returned (fix round 4, issue 2).
// executing is false for the whole span this same tracking covers a
// managed attempt merely parked in awaitAdmission's own poll loop,
// strictly before runStep's own real, side-effecting work ever starts
// (workflow.go's own markStepExecuting call, right before it): a parked
// wait that may legitimately never be admitted is always safe for Close
// to interrupt, the same way it already was before AwaitStepExecutionDone
// existed; only runStep's own real execution is ever worth waiting for.
type stepExecution struct {
	// ctx is the independent, cancellable context ensureStepExec created
	// (or that an earlier ensureStepExec call for this same attemptID
	// already created and this one attached to instead): stored on the
	// record itself so a second caller that attaches to a pre-registered
	// record gets the exact same context the first caller already has,
	// not a fresh, disconnected one of its own.
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}

	executing atomic.Bool

	// parkedForAdmission is true only while this attempt is genuinely
	// blocked in awaitAdmission's own poll loop -- an admission that may
	// legitimately never come, the one case AwaitStepExecutionDone may
	// still safely treat as abandonable even though executing is false
	// (pass 2 review, blocker 3). Every other "not executing yet" state
	// -- pre-registered before a dispatching caller's own Launch/
	// RunWorkflow call can start a goroutine for it, or already past
	// that call but not yet at markStepExecuting -- is never safe to
	// abandon: the goroutine is expected to reach real execution
	// imminently, so AwaitStepExecutionDone must wait for it instead of
	// assuming, from the mere absence of executing, that nothing is
	// coming.
	parkedForAdmission atomic.Bool
}

// attemptRow is this package's own bookkeeping for one attempt, stored in
// a table it owns in the shared onrise.db file (never in core.Store's own
// tables — AC7's "one file, two table sets" is two independent schemas
// sharing a file, not a merged one). It is what lets Recover and
// WaitForEvent rebuild a workflow's durable input from only the attempt
// ID, without any in-memory registry surviving a process restart.
type attemptRow struct {
	AttemptID  string
	RunID      string
	Gate       string
	BaseCommit string
	WorkDir    string

	// Decided, DecisionApprover and DecisionApproved record the one
	// approval/rejection Send has reserved for this attempt, if any
	// (reserveDecision), atomically and before ever calling dbos.Send.
	// They let a later, exactly-repeated Send recognize itself as a
	// duplicate instead of erroring (fix round 3, S06), and let a
	// concurrent, conflicting Send lose instead of also being delivered
	// (fix round 4, issue 3).
	//
	// Delivered records whether that reserved decision's dbos.Send has
	// actually been confirmed (markDecisionDelivered), separately from
	// Decided: a decision can be reserved well before delivery is
	// confirmed (reserveDecision commits first; the DBOS round-trip
	// that follows takes real time), and every caller that observes
	// Decided=true, Delivered=false in that window must still redeliver
	// rather than treat it as already done — deliverDecision's own
	// idempotency key is what makes any number of such redeliveries
	// collapse to at most one DBOS message (fix round 4 pass 2, issue
	// 3).
	Decided          bool
	DecisionApprover string
	DecisionApproved bool
	Delivered        bool

	// Managed and Generation are Gate 2's binding, set by bindManagedAttempt.
	Managed    bool
	Generation uint64
}

// Open builds (but does not Launch) an Engine sharing home's onrise.db
// file with store (opened separately by the caller, against the same
// root, via internal/store/sqlite.Open). exec runs each attempt's one
// step.
func Open(_ context.Context, home string, store core.Store, exec core.Executor, opts ...Option) (*Engine, error) {
	dbPath := filepath.Join(home, "onrise.db")
	db, err := openSQLiteSystemDB(dbPath)
	if err != nil {
		return nil, err
	}

	if err := ensureEngineTables(db); err != nil {
		_ = db.Close()
		return nil, err
	}

	logFile, err := os.OpenFile(filepath.Join(home, "engine.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // home is a caller-controlled ONRISE_HOME-shaped directory, never external input
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("engine: opening engine.log: %w", err)
	}
	logger := slog.New(slog.NewTextHandler(logFile, &slog.HandlerOptions{Level: slog.LevelWarn}))

	dctx, err := tdbos.NewContext(context.Background(), tdbos.Config{
		AppName:        appName,
		SQLiteSystemDB: db,
		Logger:         logger,
	})
	if err != nil {
		_ = logFile.Close()
		_ = db.Close()
		return nil, fmt.Errorf("engine: dbos.NewContext: %w", err)
	}

	e := &Engine{store: store, exec: exec, home: home, db: db, ctx: dctx}
	for _, opt := range opts {
		opt(e)
	}
	e.workDirFunc = e.defaultWorkDir
	tdbos.RegisterWorkflow(dctx, e.runAttempt)

	e.cleanup = func() {
		_ = tdbos.Shutdown(dctx, 10*time.Second)
		_ = logFile.Close()
		_ = db.Close()
	}
	return e, nil
}

// Close shuts down the underlying DBOS Context and releases the *sql.DB
// handle Open opened. Must be called before the process exits.
func (e *Engine) Close() error {
	if e.cleanup != nil {
		e.cleanup()
	}
	return nil
}

// ensureLaunched calls tdbos.Context.Launch exactly once per Engine,
// replaying every PENDING workflow for this process's ApplicationVersion.
// Start, WaitForEvent and Recover all need this to have happened before
// RunWorkflow/Recv can do anything useful, but Launch itself must run at
// most once (research.md's own finding: a second Launch on an
// already-launched Context is not what any of these methods want).
//
// launchOnce's body -- not Recover alone -- is where every still-
// unadmitted managed attempt is given its one chance to be verified
// before that replay starts (admitPendingManagedAttempts), and where a
// stepExecs placeholder is pre-registered for every attempt Launch or
// this Engine's own later RunWorkflow calls might dispatch a goroutine
// for (preregisterStepExec): whichever of Start, WaitForEvent or Recover
// reaches this gate first runs both, so neither guard depends on the
// caller happening to be Recover (pass 2 review, blockers 1 and 3) --
// pipeline.go's own Open-then-Start call path, which never calls
// Recover at all, is covered the same way.
func (e *Engine) ensureLaunched(ctx context.Context) error {
	if e.onLaunchAttempt != nil {
		e.onLaunchAttempt()
	}
	e.launchOnce.Do(func() {
		if e.prelaunchCheck != nil {
			if err := e.prelaunchCheck(); err != nil {
				e.launchErr = err
				return
			}
		}
		if err := e.admitPendingManagedAttempts(ctx); err != nil {
			e.launchErr = err
			return
		}
		e.launchErr = e.ctx.Launch()
	})
	return e.launchErr
}

// admitPendingManagedAttempts verifies every still-unadmitted managed
// attempt's bookkeeping row, and pre-registers a stepExecs placeholder
// for every attempt row at all, strictly before Launch's own replay of
// every PENDING workflow ever runs -- regardless of which caller, Start,
// WaitForEvent or Recover, triggers this Engine's one-time Launch
// (ensureLaunched's launchOnce guarantees this body runs for exactly one
// of them, whichever gets here first). Launch replays a managed attempt
// already past its first checkpointed step straight to runAttempt's
// post-step-0 code (workflow.go) without ever re-entering the admission
// guard embedded in that first RunAsStep closure -- that guard only runs
// when the closure itself is re-executed, never on a replay that resumes
// from a later checkpoint. Running this sweep here, before e.ctx.Launch()
// is ever called from any of the three callers that can trigger it
// (sync.Once), closes that gap at its source for every launch path, not
// only Recover's; runAttempt's own pre-approval-wait guard (workflow.go)
// and Recover's own redelivery guard remain this fix's other,
// independent layers for every other re-entry. An attempt this sweep
// cannot verify (recoveryAdmissionCheck finds no proof, or none is
// configured) is simply left unadmitted: Launch's replay still proceeds,
// but the per-row admission guards already embedded in that attempt's
// own workflow are what actually park it, with no signal ever sent.
//
// The pre-registration half closes AwaitStepExecutionDone's own
// "delayed start" race (pass 2 review, blocker 3): without a stepExecs
// record already in place before Launch (or this Engine's own later
// explicit RunWorkflow call in Start or Recover) can start a goroutine
// for an attempt, a caller sampling stepExecs in the gap between
// dispatch and that goroutine actually reaching ensureStepExec would see
// no entry at all and wrongly treat the attempt as safe to abandon.
// Recover's own later per-row loop deletes this placeholder again for
// any row it determines nothing will ever actually run for (already
// terminal, or declined admission and never dispatched) -- see its own
// comments -- so a stale placeholder never leaves a later
// AwaitStepExecutionDone or Cancel call waiting on a done channel
// nothing will ever close.
func (e *Engine) admitPendingManagedAttempts(ctx context.Context) error {
	rows, err := e.listAttempts(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		e.preregisterStepExec(row.AttemptID)
		if row.Managed && !e.isAttemptAdmittedNow(row.AttemptID) && e.recoveryAdmissionCheck != nil {
			if err := e.recoveryAdmissionCheck(ctx, row.AttemptID); err != nil {
				return err
			}
		}
	}
	return nil
}

// Start begins a new run: it records this package's own attempt
// bookkeeping and the Store's attempt intent, then launches the DBOS
// workflow keyed by attempt.ID. gate is the approval gate this attempt
// waits at once its step succeeds: a non-empty gate means the run sits
// in core.RunWaitingApproval until Send delivers a decision for this
// same run, gate and attempt ID (or Cancel stops it); an empty gate
// means the attempt reaches a terminal state as soon as its step
// finishes, with no approval wait (AC1's path). Start returns once the
// workflow reaches a durable waiting-for-approval point or a terminal
// state — never blocking on an approval that may arrive in a much later
// process.
func (e *Engine) Start(ctx context.Context, runID string, attempt core.Attempt, gate string) error {
	attemptID := string(attempt.ID)

	// Store's attempt intent is written FIRST, this package's own
	// attemptRow SECOND (fix round 4, issue 1): that order is what lets
	// Recover tell the two possible crash gaps apart unambiguously. A
	// crash before either write leaves the run queued with no intent at
	// all — nothing for Recover to do. A crash between them leaves the
	// Store's intent durably recorded but no attemptRow — Recover cannot
	// safely resume without the gate and worktree only attemptRow
	// carries, so it marks the run needs_reconcile instead of guessing
	// (listUnfinishedStoreAttempts). A crash after both writes (or later)
	// behaves exactly as before: Recover resumes it from attemptRow,
	// since the Store's intent is now guaranteed to already exist too.
	if err := e.store.WithTx(ctx, func(tx core.StoreTx) error {
		return tx.RecordAttemptIntent(ctx, runID, attempt)
	}); err != nil {
		return err
	}
	row := attemptRow{
		AttemptID:  attemptID,
		RunID:      runID,
		Gate:       gate,
		BaseCommit: attempt.BaseCommit,
		WorkDir:    e.workDir(runID),
	}
	touched := false
	if e.managedGeneration != nil {
		generation, fresh, genErr := e.managedGeneration(ctx, runID, attempt)
		if genErr != nil {
			return genErr
		}
		if err := e.bindManagedAttempt(ctx, row, generation); err != nil {
			return err
		}
		// Admit now, still strictly before ensureRunning/ensureLaunched/
		// RunWorkflow below ever run, and only when fresh is the
		// provider's own positive proof that this bind just reserved a
		// never-before-authorized attempt: the one case Start itself
		// can respond to without waiting on any outside verifier. A
		// non-fresh bind is left unadmitted on purpose -- the step
		// closure's own existing guard parks it safely if it is ever
		// actually dispatched, rather than this call admitting evidence
		// it never independently verified.
		if fresh {
			if err := e.AdmitManagedAttempt(ctx, attemptID, generation); err != nil {
				return err
			}
		}
		touched = true
	} else {
		var err error
		touched, err = e.saveAttemptRow(ctx, row)
		if err != nil {
			return err
		}
	}
	if !touched {
		return fmt.Errorf("%w: attempt %s", ErrManagedAttemptConflict, attemptID)
	}
	if e.onIntentRecorded != nil {
		if err := e.onIntentRecorded(runID, attemptID); err != nil {
			return err
		}
	}
	if err := e.ensureRunning(ctx, runID); err != nil {
		return err
	}
	if err := e.ensureLaunched(ctx); err != nil {
		return err
	}

	ch := e.registerWaiter(attemptID)
	defer e.waiters.Delete(attemptID)

	// Pre-register before RunWorkflow can start a goroutine for
	// attemptID: ensureLaunched's own sweep only ever pre-registers rows
	// that already existed at the moment this Engine's one-time Launch
	// ran, never this freshly-written one, when Launch already happened
	// in an earlier call (pass 2 review, blocker 3).
	e.preregisterStepExec(attemptID)
	handle, err := tdbos.RunWorkflow(e.ctx, e.runAttempt, attemptInput{AttemptID: attemptID}, tdbos.WithWorkflowID(attemptID))
	if err != nil {
		// RunWorkflow itself never started a goroutine for attemptID: the
		// placeholder just registered has nothing left to attach to it,
		// ever -- remove it now rather than leave a done channel nothing
		// will ever close for a later Cancel/AwaitStepExecutionDone call.
		e.stepExecs.Delete(attemptID)
		return err
	}

	sig := <-ch
	if sig.waitingApproval {
		return nil
	}
	_, err = handle.GetResult()
	return err
}

// WaitForEvent is both the harness-style "resume" call and this engine's
// own crash-recovery path for one attempt: idempotent at every point the
// attempt may have been interrupted. It is safe to call for an attempt
// that is already mid-flight in this process (a Start that never
// returned, because this is the same goroutine's later call) or fully
// interrupted (a fresh process, after Recover's own Launch already
// replayed it).
func (e *Engine) WaitForEvent(ctx context.Context, runID string, attemptID string) error {
	if err := e.ensureLaunched(ctx); err != nil {
		return err
	}
	if done, err := e.reportIfTerminal(attemptID); err != nil {
		// A declined admission (this package's own existing fail-closed
		// behavior) never dispatches a workflow at all: DBOS's own
		// NonExistentWorkflow here means "nothing to wait for", not a
		// failure -- the same missing-evidence tolerance Recover's own
		// loop already gives a never-dispatched row.
		if errors.Is(err, tdbos.ErrNonExistentWorkflow) {
			return nil
		}
		return err
	} else if done {
		return nil
	}

	ch := e.registerWaiter(attemptID)
	defer e.waiters.Delete(attemptID)

	select {
	case sig := <-ch:
		if sig.waitingApproval {
			return nil
		}
		return e.awaitTerminal(attemptID)
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(2 * time.Second):
		// Launch's own recovery goroutine has not reached a wait point or
		// a terminal state yet within this bound; the caller (or a later
		// WaitForEvent/Recover call) can observe the run's eventual state
		// through core.Store instead of this call blocking indefinitely.
		return fmt.Errorf("engine: wait for event on run %s attempt %s: %w", runID, attemptID, ErrWaitForEventTimeout)
	}
}

// markStepExecuting records that attemptID's current stepExecution, if
// any, has moved from merely being parked (e.g. awaitAdmission's own
// poll loop) into runStep's own real, side-effecting execution --
// AwaitStepExecutionDone's one signal for what is actually worth
// blocking on.
func (e *Engine) markStepExecuting(attemptID string) {
	if se := e.lookupStepExec(attemptID); se != nil {
		se.executing.Store(true)
	}
}

// AwaitStepExecutionDone blocks until attemptID's step has moved past
// runStep's own real execution, or ctx is cancelled first; nil
// immediately if none is actually executing right now AND this attempt
// is genuinely parked in awaitAdmission's own poll loop -- an admission
// verdict a live leader elsewhere may legitimately keep denying for as
// long as that leader runs -- which is always safe to abandon, exactly
// as it already was before this method existed. Every other
// "not executing yet" state -- no stepExecs entry recorded at all is the
// one case treated as genuinely nothing to wait for, since every
// dispatching call site pre-registers a placeholder strictly before it
// can start a goroutine for this attempt (preregisterStepExec,
// admitPendingManagedAttempts) and Recover's own per-row loop removes
// any such placeholder it determines nothing will ever actually run for
// -- is waited out instead: a record that exists but is neither parked
// for admission nor yet executing means a goroutine has been dispatched
// and is expected to reach real execution imminently, so returning nil
// here would risk exactly the race this method exists to prevent (pass
// 2 review, blocker 3: AwaitStepExecutionDone's own "delayed start"
// race). A caller recovering a managed attempt must call this --
// strictly after a WaitForEvent timeout, strictly before its own Close
// -- rather than close this Engine while its replay may still be
// actively running, or about to start running, attemptID's one real
// step: Close shuts down the underlying DBOS context, which would
// interrupt that step mid-flight; since an interrupted step's result is
// never checkpointed, the next recovery's own Launch would then replay
// (duplicate) it instead of resuming past it. This is a one-shot wait,
// never a lock: a nil result is no guarantee a step does not start
// executing again immediately after.
func (e *Engine) AwaitStepExecutionDone(ctx context.Context, attemptID string) error {
	se := e.lookupStepExec(attemptID)
	if se == nil {
		return nil
	}
	if se.parkedForAdmission.Load() && !se.executing.Load() {
		return nil
	}
	select {
	case <-se.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Send delivers one approval/rejection for runID+gate+attemptID. It
// returns ErrNoMatchingWait, without calling the underlying dbos.Send, if
// runID is not currently waiting for approval at gate under attemptID —
// including a run that has already been cancelled or reached a terminal
// state: a late or mismatched decision is ignored, never resuming or
// otherwise mutating that run.
func (e *Engine) Send(ctx context.Context, runID, gate, attemptID, approver string, approved bool) error {
	row, err := e.loadAttemptRow(ctx, attemptID)
	if err != nil {
		if isNoRows(err) {
			return ErrNoMatchingWait
		}
		return err
	}
	if row.RunID != runID || row.Gate != gate {
		return ErrNoMatchingWait
	}

	if row.Managed && !e.isAttemptAdmittedNow(attemptID) {
		return fmt.Errorf("%w: attempt %s", ErrManagedAttemptUnproven, attemptID)
	}

	if row.Decided {
		// Fix round 3 (S06): the exact same decision, delivered again
		// (e.g. a redelivery), is idempotent and changes nothing. Any
		// other decision for an attempt that has already decided is
		// exactly the "different decision on a run that is no longer
		// waiting" case ErrNoMatchingWait stays for.
		if row.DecisionApprover != approver || row.DecisionApproved != approved {
			return ErrNoMatchingWait
		}
		// Fix round 4 pass 2, issue 3: Delivered, not run state, is the
		// single source of truth for "is there anything left to do."
		// Once delivered is confirmed, this is a true no-op that never
		// touches DBOS again — no matter how many more identical Sends
		// arrive, sequentially or concurrently. Before it's confirmed
		// (a crash between reserveDecision's commit and markDecisionDelivered's,
		// or simply racing the reservation's own winner while it is
		// still delivering), redeliver: deliverDecision's idempotency
		// key makes that safe even if many callers race here at once.
		if row.Delivered {
			return nil
		}
		return e.deliverAndMarkDecision(ctx, attemptID, gate, approver, approved)
	}

	run, err := e.getRun(ctx, runID)
	if err != nil {
		return err
	}
	if run.State != core.RunWaitingApproval {
		return ErrNoMatchingWait
	}

	// Fix round 4, issue 3: reserve the decision atomically, conditioned
	// on "not yet decided", before ever calling dbos.Send — this is what
	// makes two concurrent or retried Sends for the same attempt resolve
	// to exactly one winner instead of both being delivered.
	reserved, err := e.reserveDecision(ctx, attemptID, approver, approved)
	if err != nil {
		return err
	}
	if !reserved {
		// Lost the race: reread to see which decision actually won.
		row, err := e.loadAttemptRow(ctx, attemptID)
		if err != nil {
			return err
		}
		if row.DecisionApprover != approver || row.DecisionApproved != approved {
			return ErrNoMatchingWait
		}
		if row.Delivered {
			return nil
		}
		return e.deliverAndMarkDecision(ctx, attemptID, gate, approver, approved)
	}

	return e.deliverAndMarkDecision(ctx, attemptID, gate, approver, approved)
}

// decisionIdempotencyKey derives a stable key for attemptID's one
// decision, so dbos.Send's own idempotency (WithIdempotencyKey, DBOS
// v1.11.0) deduplicates every delivery attempt for it down to at most
// one notification row — the only thing that makes concurrent or
// repeated calls into deliverDecision for the same decision safe (fix
// round 4 pass 2, issue 3). attemptID alone would already be unique
// per decision (only one is ever reserved per attempt), but the full
// decision is folded in too so the key documents what it protects.
func decisionIdempotencyKey(attemptID, gate, approver string, approved bool) string {
	return fmt.Sprintf("%s:%s:%s:%t", attemptID, gate, approver, approved)
}

// deliverDecision sends attemptID's already-reserved decision to its
// blocked DBOS workflow, keyed so DBOS delivers it at most once no
// matter how many times this is called for the same decision. The
// caller must have already reserved exactly this decision via
// reserveDecision (or be redelivering one Recover or an earlier Send
// already reserved) — this never reserves anything itself.
func (e *Engine) deliverDecision(attemptID, gate, approver string, approved bool) error {
	client, cleanup, err := e.newClient()
	if err != nil {
		return err
	}
	defer cleanup()

	decision := approvalDecision{Gate: gate, Approver: approver, Approved: approved}
	key := decisionIdempotencyKey(attemptID, gate, approver, approved)
	return tdbos.Send(client, attemptID, decision, approvalTopic, tdbos.WithIdempotencyKey(key))
}

// deliverAndMarkDecision delivers attemptID's reserved decision and then
// records that delivery succeeded (markDecisionDelivered), so a later
// Send or Recover for the same attempt can tell "nothing left to do"
// apart from "still needs (re)delivering" without ever having to call
// dbos.Send just to find out (fix round 4 pass 2, issue 3).
func (e *Engine) deliverAndMarkDecision(ctx context.Context, attemptID, gate, approver string, approved bool) error {
	if err := e.deliverDecision(attemptID, gate, approver, approved); err != nil {
		return err
	}
	return e.markDecisionDelivered(ctx, attemptID)
}

// AdmitManagedAttempt is Gate 2's admission seam, called once a separate
// (out-of-scope) activation branch verifies attemptID's proof at generation.
func (e *Engine) AdmitManagedAttempt(ctx context.Context, attemptID string, generation uint64) error {
	row, err := e.loadAttemptRow(ctx, attemptID)
	if err != nil {
		if isNoRows(err) {
			return ErrNoMatchingWait
		}
		return err
	}
	if !row.Managed {
		return fmt.Errorf("engine: attempt %s is not a managed attempt", attemptID)
	}
	if generation != row.Generation {
		return fmt.Errorf("%w: attempt %s", ErrManagedAttemptGenerationMismatch, attemptID)
	}
	e.admitted.Store(attemptID, generation)
	return nil
}

// Cancel stops runID's attempt: a no-op returning nil if the run has
// already reached a terminal state (fix round 3, S07; matches
// harness.Engine.Cancel's contract). Otherwise it cancels the DBOS
// workflow (which interrupts a Recv it may be blocked in), then moves
// the run to core.RunCancelled via store.UpdateRunState keyed to
// version.
func (e *Engine) Cancel(ctx context.Context, runID string, attempt core.Attempt, version int) error {
	run, err := e.getRun(ctx, runID)
	if err != nil {
		return err
	}
	if run.State.IsTerminal() {
		return nil
	}

	// Fix round 4, issue 2: cancel this attempt's own, independent step
	// context (ensureStepExec/stepExecs) before touching DBOS at all, and
	// wait for runStep to actually return. DBOS's own CancelWorkflow does
	// not reliably propagate into an in-process, actively executing
	// step's context when the workflow has no deadline configured (ours
	// never do) — so this package tracks and cancels its own context for
	// an in-flight step, never relying on DBOS to do it. This is
	// in-process only: it has no effect on a step executing in a
	// different process. Bounded by ctx, not merely by se.done, so a
	// caller is never left waiting indefinitely (pass 2 review, blocker
	// 3: "no indefinite waits") -- including the edge case of a
	// pre-registered placeholder nothing will ever actually run for
	// (Recover's own per-row loop already removes those it can prove,
	// but this call may race that cleanup).
	if se := e.lookupStepExec(string(attempt.ID)); se != nil {
		se.cancel()
		select {
		case <-se.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	client, cleanup, err := e.newClient()
	if err != nil {
		return err
	}
	defer cleanup()

	if err := tdbos.CancelWorkflow(client, string(attempt.ID)); err != nil && !errors.Is(err, tdbos.ErrNonExistentWorkflow) {
		return err
	}

	return e.store.WithTx(ctx, func(tx core.StoreTx) error {
		return tx.UpdateRunState(ctx, runID, version, core.RunCancelled)
	})
}

// Recover is called once at process startup, before serving any request:
// it Launches DBOS (replaying every PENDING workflow for this process's
// ApplicationVersion) and then starts a fresh workflow, with the same
// WithWorkflowID dedup Start itself uses, for any attempt this package's
// own bookkeeping still has a row for but that has no DBOS workflow at
// all — the case where Start (or a prior Recover) recorded intent but was
// killed before ever calling RunWorkflow. With zero unfinished attempts
// recorded, this is just the Launch call, which returns in well under a
// second (AC4).
func (e *Engine) Recover(ctx context.Context) error {
	// Every still-unadmitted managed attempt is now verified, and every
	// row's own stepExecs placeholder pre-registered, inside
	// ensureLaunched's own launchOnce -- strictly before e.ctx.Launch()
	// itself ever runs -- so that the same guard applies no matter which
	// of Start, WaitForEvent or Recover is the caller that actually
	// triggers this Engine's one-time Launch (pass 2 review, blocker 1
	// and blocker 3; see admitPendingManagedAttempts). The per-row loop
	// below still runs recoveryAdmissionCheck again for a
	// never-dispatched row (idempotent: it no-ops once already admitted),
	// and runAttempt's own pre-approval-wait guard (workflow.go) is this
	// fix's second, independent layer for every other re-entry.
	if err := e.ensureLaunched(ctx); err != nil {
		return err
	}

	rows, err := e.listAttempts(ctx)
	if err != nil {
		return err
	}
	known := make(map[string]bool, len(rows))
	for _, row := range rows {
		known[row.AttemptID] = true

		if handle, err := tdbos.RetrieveWorkflow[attemptResult](e.ctx, row.AttemptID); err != nil {
			if !errors.Is(err, tdbos.ErrNonExistentWorkflow) {
				return err
			}
			if row.Managed && !e.isAttemptAdmittedNow(row.AttemptID) {
				if e.recoveryAdmissionCheck != nil {
					if err := e.recoveryAdmissionCheck(ctx, row.AttemptID); err != nil {
						return err
					}
				}
				if !e.isAttemptAdmittedNow(row.AttemptID) {
					// Declined, or nothing ever verified it: this row's
					// own stepExecs placeholder (admitPendingManagedAttempts,
					// above, via ensureLaunched) will never be dispatched
					// to DBOS at all now -- remove it so a later
					// Cancel/AwaitStepExecutionDone call for it never
					// waits on a done channel nothing will ever close
					// (pass 2 review, blocker 3).
					e.stepExecs.Delete(row.AttemptID)
					if err := e.markNeedsReconcile(ctx, row.RunID); err != nil {
						return err
					}
					continue
				}
			}
			if err := e.ensureRunning(ctx, row.RunID); err != nil {
				return err
			}
			// Pre-register before this explicit RunWorkflow call can
			// start a goroutine for row.AttemptID: this row did not
			// exist yet the one time ensureLaunched's own sweep ran, if
			// Launch already happened in an earlier call on this Engine
			// (pass 2 review, blocker 3).
			e.preregisterStepExec(row.AttemptID)
			if _, werr := tdbos.RunWorkflow(e.ctx, e.runAttempt, attemptInput{AttemptID: row.AttemptID}, tdbos.WithWorkflowID(row.AttemptID)); werr != nil {
				e.stepExecs.Delete(row.AttemptID)
				return werr
			}
		} else if st, serr := handle.GetStatus(); serr == nil {
			switch st.Status {
			case tdbos.WorkflowStatusSuccess, tdbos.WorkflowStatusError, tdbos.WorkflowStatusCancelled:
				// Already terminal: Launch never starts a replay goroutine
				// for it, so nothing will ever attach to (and clean up)
				// the placeholder admitPendingManagedAttempts stored for
				// it before Launch ran -- remove it now, for the same
				// reason as the declined-admission branch above (pass 2
				// review, blocker 3).
				e.stepExecs.Delete(row.AttemptID)
			}
		}

		// fix round 4, issue 3: a decision Send already reserved but
		// never confirmed delivered to DBOS (a crash between the two)
		// must be redelivered here, not left stranded — Launch (above)
		// only replays a workflow's own last checkpoint; it does not
		// resend a message nobody ever sent. deliverAndMarkDecision's
		// idempotency key (fix round 4 pass 2) makes this safe even if
		// the earlier, crashed call's own dbos.Send had actually landed
		// moments before the crash: redelivering adds no second message.
		//
		// A managed attempt still unadmitted in this process at this
		// point (the sweep above already gave it its one verification
		// attempt, via ensureLaunched, strictly before Launch) must
		// never be redelivered to either: doing so would resume -- and
		// finish -- this run's Recv without this process ever having
		// proven the attempt replay-safe, bypassing Send's own identical
		// guard (row.Managed && !isAttemptAdmittedNow) for the exact
		// same decision (pass 2 review, blocker 1: unknown evidence must
		// park without signal). Left exactly as it is: no redelivery, no
		// other state change; a later Send or Recover call redelivers
		// once admission is proven.
		if row.Decided && !row.Delivered && (!row.Managed || e.isAttemptAdmittedNow(row.AttemptID)) {
			run, err := e.getRun(ctx, row.RunID)
			if err != nil {
				return err
			}
			if run.State == core.RunWaitingApproval {
				if err := e.deliverAndMarkDecision(ctx, row.AttemptID, row.Gate, row.DecisionApprover, row.DecisionApproved); err != nil {
					return err
				}
			}
		}
	}

	// fix round 4, issue 1: an attempt the Store knows was intended but
	// this package's own bookkeeping never recorded (a crash between
	// Start's two writes) cannot be safely resumed — only attemptRow
	// carries the gate and worktree a resume needs — so the run is
	// marked needs_reconcile instead of guessed at.
	storeAttempts, err := e.listUnfinishedStoreAttempts(ctx)
	if err != nil {
		return err
	}
	for _, sa := range storeAttempts {
		if known[sa.AttemptID] {
			continue
		}
		if err := e.markNeedsReconcile(ctx, sa.RunID); err != nil {
			return err
		}
	}
	return nil
}

// unfinishedStoreAttempt is one row read directly from
// internal/store/sqlite's own runs+attempts tables (listUnfinishedStoreAttempts):
// an attempt whose intent core.Store durably recorded, for a run that is
// not yet terminal.
type unfinishedStoreAttempt struct {
	AttemptID string
	RunID     string
}

// listUnfinishedStoreAttempts reads core.Store's own "runs" and
// "attempts" tables directly off the shared onrise.db file: core.Store
// exposes no method to list them, and a raw, read-only query against its
// own already-known schema (internal/store/sqlite/migrations/0001_init.sql)
// is the only way Recover can tell whether Start's first write
// (RecordAttemptIntent) landed when its second (saveAttemptRow) did not
// (fix round 4, issue 1). This never writes to either table: ownership of
// them stays entirely with core.Store/internal/store/sqlite.
func (e *Engine) listUnfinishedStoreAttempts(ctx context.Context) ([]unfinishedStoreAttempt, error) {
	rows, err := e.db.QueryContext(ctx, `
		SELECT a.id, a.run_id
		FROM attempts a
		JOIN runs r ON r.id = a.run_id
		WHERE r.state IN ('queued', 'running', 'waiting_approval')
	`)
	if err != nil {
		return nil, fmt.Errorf("engine: list unfinished store attempts: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []unfinishedStoreAttempt
	for rows.Next() {
		var sa unfinishedStoreAttempt
		if err := rows.Scan(&sa.AttemptID, &sa.RunID); err != nil {
			return nil, fmt.Errorf("engine: scan unfinished store attempt: %w", err)
		}
		out = append(out, sa)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("engine: list unfinished store attempts: %w", err)
	}
	return out, nil
}

// markNeedsReconcile moves runID to core.RunNeedsReconcile, idempotently
// and regardless of which of RunQueued, RunRunning or RunWaitingApproval
// it currently sits in: core's own transition table only allows
// RunRunning -> RunNeedsReconcile directly, so this goes via RunRunning
// first when the run isn't there already. A run already in
// RunNeedsReconcile is left alone — routing it back through RunRunning
// first, the way a naive "always ensureRunning then ensureState" would,
// is itself a valid transition and would wrongly move it back out; terminal, too, is left alone.
func (e *Engine) markNeedsReconcile(ctx context.Context, runID string) error {
	run, err := e.getRun(ctx, runID)
	if err != nil {
		return err
	}
	if run.State == core.RunNeedsReconcile || run.State.IsTerminal() {
		return nil
	}
	if run.State != core.RunRunning {
		if err := e.ensureState(ctx, runID, core.RunRunning); err != nil {
			return err
		}
	}
	return e.ensureState(ctx, runID, core.RunNeedsReconcile)
}

// newClient opens a second *sql.DB against the same onrise.db file as a
// DBOS Client, not the already-Launched Context: Send and Cancel need
// only Send/CancelWorkflow, and a Client needs no Launch() at all. Reusing
// e.ctx directly for these would be safe too (Context embeds Client), but
// a dedicated short-lived handle keeps this package's one Launch call
// (ensureLaunched) the only place that can ever trigger DBOS's recovery
// pass, matching spike/dbos/engine.go's own newClient rationale.
func (e *Engine) newClient() (tdbos.Client, func(), error) {
	dbPath := filepath.Join(e.home, "onrise.db")
	db, err := openSQLiteSystemDB(dbPath)
	if err != nil {
		return nil, nil, err
	}
	client, err := tdbos.NewClient(context.Background(), tdbos.ClientConfig{AppName: appName, SQLiteSystemDB: db})
	if err != nil {
		_ = db.Close()
		return nil, nil, fmt.Errorf("engine: dbos.NewClient: %w", err)
	}
	cleanup := func() {
		_ = tdbos.Shutdown(client, 10*time.Second)
		_ = db.Close()
	}
	return client, cleanup, nil
}

// workDir returns the worktree directory this package uses for runID's
// attempts: one fixed directory per run, under this Engine's home.
func (e *Engine) workDir(runID string) string {
	return e.workDirFunc(runID)
}

func (e *Engine) defaultWorkDir(runID string) string {
	return filepath.Join(e.home, "worktrees", runID)
}

// ensureStepExec returns attemptID's current stepExecution record and
// its independent, cancellable context (Cancel can cancel it
// independently of DBOS's own workflow context) -- attaching to a
// record a dispatching caller (preregisterStepExec, from Start,
// Recover, or ensureLaunched's own admitPendingManagedAttempts sweep)
// already registered for it moments earlier, instead of always creating
// a fresh one. That reuse is what makes a stepExecs record span the
// whole gap from a caller deciding to dispatch attemptID's workflow
// through to that workflow's goroutine actually reaching this call: a
// caller sampling stepExecs in between (AwaitStepExecutionDone, Cancel)
// sees the same, continuous record either way, rather than racing a
// fresh one this call alone would otherwise create (pass 2 review,
// blocker 3).
func (e *Engine) ensureStepExec(attemptID string) (context.Context, *stepExecution) {
	ctx, cancel := context.WithCancel(context.Background())
	se := &stepExecution{ctx: ctx, cancel: cancel, done: make(chan struct{})}
	actual, loaded := e.stepExecs.LoadOrStore(attemptID, se)
	existing, ok := actual.(*stepExecution)
	if !ok {
		return ctx, se
	}
	if loaded {
		cancel() // this call's own, unused context/cancel is discarded; the pre-registered record wins.
		return existing.ctx, existing
	}
	return ctx, existing
}

// preregisterStepExec pre-creates attemptID's stepExecution record, if
// none exists yet, strictly before a dispatching call (tdbos.RunWorkflow
// or e.ctx.Launch's own internal replay) can start a goroutine for it --
// see ensureStepExec and admitPendingManagedAttempts.
func (e *Engine) preregisterStepExec(attemptID string) {
	e.ensureStepExec(attemptID)
}

// lookupStepExec returns attemptID's current stepExecution record, or
// nil if none is registered.
func (e *Engine) lookupStepExec(attemptID string) *stepExecution {
	v, ok := e.stepExecs.Load(attemptID)
	if !ok {
		return nil
	}
	se, ok := v.(*stepExecution)
	if !ok {
		return nil
	}
	return se
}

// endStepExec stops tracking attemptID's stepExecution record -- se, the
// exact record ensureStepExec returned for this call -- and signals that
// its real, side-effecting work, if any ever started, has fully
// returned. Calling this only after tdbos.RunAsStep itself has already
// returned, rather than deferring it from inside RunAsStep's own closure
// as before, means this signal never fires before DBOS's own durable
// checkpoint write for that step -- which happens inside RunAsStep,
// after the closure returns but before RunAsStep itself does -- is
// actually complete: a caller that reacts to this signal by closing this
// Engine can no longer land in the gap between "done signalled" and
// "actually safe to interrupt" (pass 2 review, blocker 3).
// CompareAndDelete, not a plain delete, so this never removes a
// different record some other call may have stored for attemptID since.
func (e *Engine) endStepExec(attemptID string, se *stepExecution) {
	e.stepExecs.CompareAndDelete(attemptID, se)
	close(se.done)
}

func (e *Engine) registerWaiter(attemptID string) chan waitSignal {
	ch := make(chan waitSignal, 2)
	e.waiters.Store(attemptID, ch)
	return ch
}

func (e *Engine) signalWaiter(attemptID string, s waitSignal) {
	v, ok := e.waiters.Load(attemptID)
	if !ok {
		return
	}
	ch, ok := v.(chan waitSignal)
	if !ok {
		return
	}
	select {
	case ch <- s:
	default:
	}
}

func (e *Engine) getRun(ctx context.Context, runID string) (core.Run, error) {
	var run core.Run
	err := e.store.WithTx(ctx, func(tx core.StoreTx) error {
		var err error
		run, err = tx.GetRun(ctx, runID)
		return err
	})
	return run, err
}

func isNoRows(err error) bool {
	return errors.Is(err, sql.ErrNoRows)
}

// ensureRunning moves runID to core.RunRunning, idempotently (see
// ensureState). Used before a fresh RunWorkflow call, in Start and in
// Recover's "intent recorded but no workflow yet" branch.
func (e *Engine) ensureRunning(ctx context.Context, runID string) error {
	return e.ensureState(ctx, runID, core.RunRunning)
}

// ensureState moves runID to to if it is not already there, and is a
// no-op if it is. This is what makes a plain-code state transition
// inside the workflow function (runAttempt, finishRun,
// recordApprovalAndFinish) safe to re-execute on a DBOS replay: unlike a
// RunAsStep closure, ordinary Go code between steps runs again every
// time the workflow function itself is replayed (after a real process
// restart, or DBOS's own internal retry), even though a step it already
// checkpointed is not rerun. Without this idempotency, a second
// identical UpdateRunState call — e.g. RunWaitingApproval again, once
// the first call already landed — would fail on core's own "no
// transition from a state to itself" rule, turning a successful replay
// into a permanently errored workflow. It is never called with to equal
// a state another writer might legitimately still move away from (e.g.
// never called with to=RunRunning from inside a replay that is
// genuinely waiting for approval): callers choose to to match exactly
// what their own code path is about to make durable.
func (e *Engine) ensureState(ctx context.Context, runID string, to core.RunState) error {
	run, err := e.getRun(ctx, runID)
	if err != nil {
		return err
	}
	if run.State == to {
		return nil
	}
	return e.store.WithTx(ctx, func(tx core.StoreTx) error {
		return tx.UpdateRunState(ctx, runID, run.Version, to)
	})
}
