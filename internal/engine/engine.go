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
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	tdbos "github.com/dbos-inc/dbos-transact-golang/dbos"
	_ "github.com/dbos-inc/dbos-transact-golang/dbos/driver/sqlite" // registers the "sqlite" database/sql driver name Config.SQLiteSystemDB needs

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/procs"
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

// defaultShutdownTimeout bounds Close's one call to tdbos.Shutdown.
const defaultShutdownTimeout = 10 * time.Second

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

// ErrShutdownIncomplete means Close could not drain active work within its
// timeout, or DBOS Shutdown reported pending work. Close leaves
// the backing *sql.DB and log file handles open rather than close them
// out from under that still-running execution: the caller can retry
// Close once the pending work actually finishes (see Close's doc).
var ErrShutdownIncomplete = errors.New("engine: dbos shutdown incomplete, execution still active")
var ErrEngineClosing = errors.New("engine: closing")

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
	logFile *os.File
	ctx     tdbos.Context
	cleanup func() error

	// closeMu serializes Close (so two competing callers never both race
	// the same underlying tdbos.Shutdown/db.Close), and closed tracks
	// whether the backing handles have actually been released yet --
	// see Close's doc for why a timed-out Shutdown must leave both false.
	closeMu      sync.Mutex
	closed       bool
	stepsMu      sync.Mutex
	activeSteps  map[string]chan struct{}
	stepsClosing bool
	startsMu     sync.Mutex
	activeStarts map[chan struct{}]struct{}
	closing      bool

	// shutdownTimeout bounds each Close's single wait on tdbos.Shutdown.
	// Defaulted in Open; a test can lower it (SetShutdownTimeoutForTest)
	// to exercise the "still active" path without a real multi-second wait.
	shutdownTimeout time.Duration

	launchOnce       sync.Once
	launchErr        error
	prelaunchCheck   func() error
	onLaunchAttempt  func()
	onWaitSignal     func(string, waitSignal)
	onWaitSignalDone func(string, waitSignal)
	onWaitRegistered func(string)

	waiters   sync.Map // map[string]chan waitSignal
	stepExecs sync.Map // map[string]*stepExecution

	// admitted holds attempt IDs AdmitManagedAttempt verified, for this
	// process's lifetime only -- never persisted, so a restart starts empty.
	admitted sync.Map
	claimsMu sync.Mutex
	claims   map[string]*os.File

	// managedGeneration, set by WithManagedGeneration, is the durable
	// generation (ownership.BindGeneration's own value) this Engine's one
	// attempt is bound to. Zero (the default, every existing caller) keeps
	// Start writing the legacy, unmanaged attemptRow exactly as before;
	// non-zero makes Start bind a managed row at that generation instead
	// (Factory #100's activation -- the pipeline mints this value before
	// Open, so the engine's own binding and the host's later fenced launch
	// agree on one generation, never two independently minted ones).
	managedGeneration uint64

	// ownershipRecover decides whether a managed, unadmitted attempt's
	// launch evidence proves it is safe to replay. Defaulted to
	// procs.VerifyLaunchReplaySafe in Open: ownership.Recover's own
	// decision stands for anything it already resolves (a never-launched
	// Reserved record, or a lock it cannot acquire -- live-leader
	// protection unchanged), and only a launch it hands back
	// unresolved for crossing authorization is escalated through a
	// real, kernel-verified drain-proof query against the exact helper
	// that launch's own record names (ownership.FenceDrained via
	// internal/drainpeer) before ever being treated as safe to replay.
	// Always that function in production, so this is not a flag -- just
	// a seam a test can still point elsewhere.
	ownershipRecover func(context.Context, string) (ownership.Decision, error)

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
}

// Option configures an Engine before it can be launched.
type Option func(*Engine)

// WithPrelaunchCheck installs an optional, per-Engine check before DBOS Launch.
// A nil check leaves the existing launch behavior unchanged. A failed check is
// cached by the Engine's launchOnce, so this Engine cannot retry it.
func WithPrelaunchCheck(check func() error) Option {
	return func(e *Engine) { e.prelaunchCheck = check }
}

// WithManagedGeneration binds this Engine's one attempt to generation
// (ownership.BindGeneration's own durable value for it), so Start marks
// it managed instead of writing the legacy unmanaged row. generation == 0
// (the default) leaves Start's unmanaged path unchanged.
func WithManagedGeneration(generation uint64) Option {
	return func(e *Engine) { e.managedGeneration = generation }
}

// stepExecution tracks one attempt's currently executing step, so Cancel
// can interrupt it: cancel stops core.Executor.Run's context, and done
// closes once runStep has actually returned (fix round 4, issue 2).
// token is the one value proving a context genuinely came from this
// specific, currently in-flight dispatch -- see AdmitStepLaunch. ctx is
// that same dispatch's own context (the one core.Executor.Run itself
// received): AdmitStepLaunch re-checks ctx.Err() through this trusted,
// e.stepExecs-held reference, not only the caller-supplied ctx
// argument, so a cancellation already delivered to the genuine dispatch
// is still caught even if a caller presents a detached context that
// merely carries the same token value but never itself cancels.
type stepExecution struct {
	cancel context.CancelFunc
	done   chan struct{}
	token  *dispatchToken
	ctx    context.Context
}

// dispatchToken is engine-issued, inseparable authority for one
// attempt's one currently in-flight step dispatch: beginStepExec embeds
// a fresh instance into the context core.Executor.Run itself receives,
// and stores the same pointer on stepExecs. AdmitStepLaunch requires an
// exact pointer match against the live stepExecs entry for the named
// attempt -- so admission is reachable only from inside the actual
// engine-dispatched call for that attempt's current invocation, never
// from an unrelated context, a stale one from a step that already
// returned (beginStepExec's cleanup deletes the stepExecs entry), or by
// supplying a different attemptID than the token's own.
type dispatchToken struct {
	attemptID string
}

type dispatchTokenKey struct{}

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
	Managed     bool
	Generation  uint64
	LaunchSteps string
}

// Open builds (but does not Launch) an Engine sharing home's onrise.db
// file with store (opened separately by the caller, against the same
// root, via internal/store/sqlite.Open). exec runs each attempt's one
// step.
func Open(_ context.Context, home string, store core.Store, exec core.Executor, opts ...Option) (*Engine, error) {
	executorID := string(core.NewAttemptID())
	owner, acquired, err := tryExecutorLock(home, executorID)
	if err != nil {
		return nil, fmt.Errorf("engine: acquire executor ownership: %w", err)
	}
	if !acquired {
		return nil, errors.New("engine: executor ID collision")
	}
	dbPath := filepath.Join(home, "onrise.db")
	db, err := openSQLiteSystemDB(dbPath)
	if err != nil {
		_ = unlockExecutor(owner)
		return nil, err
	}

	if err := ensureEngineTables(db); err != nil {
		_ = db.Close()
		_ = unlockExecutor(owner)
		return nil, err
	}

	logFile, err := os.OpenFile(filepath.Join(home, "engine.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // home is a caller-controlled ONRISE_HOME-shaped directory, never external input
	if err != nil {
		_ = db.Close()
		_ = unlockExecutor(owner)
		return nil, fmt.Errorf("engine: opening engine.log: %w", err)
	}
	logger := slog.New(slog.NewTextHandler(logFile, &slog.HandlerOptions{Level: slog.LevelWarn}))

	dctx, err := tdbos.NewContext(context.Background(), tdbos.Config{
		AppName:        appName,
		ExecutorID:     executorID,
		SQLiteSystemDB: db,
		Logger:         logger,
	})
	if err != nil {
		_ = logFile.Close()
		_ = db.Close()
		_ = unlockExecutor(owner)
		return nil, fmt.Errorf("engine: dbos.NewContext: %w", err)
	}
	if dctx.GetExecutorID() != executorID {
		_ = logFile.Close()
		_ = db.Close()
		_ = unlockExecutor(owner)
		return nil, errors.New("engine: DBOS executor ID overridden; ownership cannot be proven")
	}

	e := &Engine{store: store, exec: exec, home: home, db: db, logFile: logFile, ctx: dctx, shutdownTimeout: defaultShutdownTimeout, activeSteps: make(map[string]chan struct{}), activeStarts: make(map[chan struct{}]struct{}), claims: make(map[string]*os.File)}
	for _, opt := range opts {
		opt(e)
	}
	if e.ownershipRecover == nil {
		e.ownershipRecover = procs.VerifyLaunchReplaySafe
	}
	e.workDirFunc = e.defaultWorkDir
	tdbos.RegisterWorkflow(dctx, e.runAttempt)

	e.cleanup = func() error {
		e.closeMu.Lock()
		defer e.closeMu.Unlock()
		if e.closed {
			return nil
		}
		timeout := e.shutdownTimeout
		if timeout <= 0 {
			timeout = defaultShutdownTimeout
		}
		// A DBOS shutdown cancels workflows before waiting for their step
		// checkpoints. Let active steps finish their durable RunAsStep first.
		deadline := time.NewTimer(timeout)
		defer deadline.Stop()
		e.startsMu.Lock()
		e.closing = true
		pendingStarts := make([]<-chan struct{}, 0, len(e.activeStarts))
		for done := range e.activeStarts {
			pendingStarts = append(pendingStarts, done)
		}
		e.startsMu.Unlock()
		for _, done := range pendingStarts {
			select {
			case <-done:
			case <-deadline.C:
				return ErrShutdownIncomplete
			}
		}
		e.stepsMu.Lock()
		e.stepsClosing = true
		pendingSteps := make([]<-chan struct{}, 0, len(e.activeSteps))
		for _, done := range e.activeSteps {
			pendingSteps = append(pendingSteps, done)
		}
		e.stepsMu.Unlock()
		for _, done := range pendingSteps {
			select {
			case <-done:
			case <-deadline.C:
				return ErrShutdownIncomplete
			}
		}
		if err := tdbos.Shutdown(dctx, timeout); err != nil {
			// DBOS reports work still pending -- an in-flight step, the
			// queue runner or a background job did not stop within
			// timeout. Closing db/logFile now would sever the shared
			// SQLite handle out from under that still-running execution
			// (corrupting whatever it is mid-write on) and would free
			// this home for a second engine to open and start its own
			// recovery pass racing the first (competing replay). Leave
			// both handles open and report it instead: the caller can
			// retry Close once the pending work actually finishes --
			// tdbos.Shutdown itself resets its one-shot guard on a
			// timeout, so the retry re-attempts the full sequence rather
			// than silently no-oping.
			return fmt.Errorf("%w: %v", ErrShutdownIncomplete, err)
		}
		var claimErr error
		e.claimsMu.Lock()
		for id, claim := range e.claims {
			claimErr = errors.Join(claimErr, unlockExecutor(claim))
			delete(e.claims, id)
		}
		e.claimsMu.Unlock()
		closeErr := errors.Join(logFile.Close(), db.Close(), unlockExecutor(owner), claimErr)
		e.closed = true
		return closeErr
	}
	return e, nil
}

// Close shuts down the underlying DBOS Context, bounded by
// shutdownTimeout, and releases the *sql.DB and log file handles Open
// opened -- but only once that shutdown actually completes with nothing
// pending. If DBOS reports an in-flight step, the queue runner or a
// background job still running when the timeout expires, Close leaves
// both handles open and returns ErrShutdownIncomplete rather than
// closing them out from under still-active execution: closing early
// would risk corrupting whatever that execution is mid-write on, and
// would free this engine's home for a second one to open and start a
// competing recovery pass while the first is still running. Close is
// safe to retry: each call bounds its own wait and a prior timeout
// leaves the Engine exactly as able to retry as it was before the
// call, so callers should keep retrying until it returns nil. Must be
// called (and eventually succeed) before the process exits.
func (e *Engine) Close() error {
	if e.cleanup == nil {
		return nil
	}
	return e.cleanup()
}

// ensureLaunched calls tdbos.Context.Launch exactly once per Engine, then
// recovers PENDING workflows whose prior executor is no longer active.
// Start, WaitForEvent and Recover all need this to have happened before
// RunWorkflow/Recv can do anything useful, but Launch itself must run at
// most once (research.md's own finding: a second Launch on an
// already-launched Context is not what any of these methods want).
func (e *Engine) ensureLaunched() error {
	if e.onLaunchAttempt != nil {
		e.onLaunchAttempt()
	}
	e.launchOnce.Do(func() {
		if err := e.claimPendingManaged(); err != nil {
			e.launchErr = err
			return
		}
		if e.prelaunchCheck != nil {
			if err := e.prelaunchCheck(); err != nil {
				e.launchErr = err
				return
			}
		}
		e.launchErr = e.ctx.Launch()
		if e.launchErr == nil {
			e.launchErr = e.recoverInactiveExecutors()
		}
	})
	return e.launchErr
}

// claimPendingManaged runs before DBOS Launch, which may itself replay PENDING workflows.
// The stable lock is held until shutdown has drained every workflow.
func (e *Engine) claimPendingManaged() error {
	rows, err := e.listAttempts(context.Background())
	if err != nil {
		return err
	}
	for _, row := range rows {
		if !row.Managed {
			continue
		}
		run, err := e.getRun(context.Background(), row.RunID)
		if err != nil {
			return err
		}
		if run.State.IsTerminal() {
			continue
		}
		if !e.claimManaged(row.AttemptID) {
			return fmt.Errorf("engine: managed attempt %s is claimed by another engine", row.AttemptID)
		}
	}
	return nil
}

func (e *Engine) claimManaged(attemptID string) bool {
	e.claimsMu.Lock()
	defer e.claimsMu.Unlock()
	if e.claims[attemptID] != nil {
		return true
	}
	claim, ok, err := tryExecutorLock(e.home, "managed:"+attemptID)
	if err != nil || !ok {
		return false
	}
	e.claims[attemptID] = claim
	return true
}

func (e *Engine) hasClaim(attemptID string) bool {
	e.claimsMu.Lock()
	defer e.claimsMu.Unlock()
	return e.claims[attemptID] != nil
}

func (e *Engine) managedLaunchSteps() ([]string, error) {
	steps := []string{runAgentCheckName}
	if provider, ok := e.exec.(interface{ ManagedLaunchSteps() []string }); ok {
		steps = provider.ManagedLaunchSteps()
	}
	if len(steps) == 0 {
		return nil, ErrManagedProofRequired
	}
	seen := make(map[string]bool, len(steps))
	for _, step := range steps {
		if seen[step] {
			return nil, ErrManagedProofRequired
		}
		if _, err := ownership.LaunchID("attempt", step); err != nil {
			return nil, err
		}
		seen[step] = true
	}
	return steps, nil
}

// proveManagedLaunches accepts only the first expected launch fenced before
// authorization and no other launch evidence. Any later or foreign record
// means the attempt may already have progressed and needs reconciliation.
func (e *Engine) proveManagedLaunches(ctx context.Context, row attemptRow) bool {
	var baseCommit string
	if err := e.db.QueryRowContext(ctx, `SELECT base_commit FROM attempts WHERE id = ? AND run_id = ?`, row.AttemptID, row.RunID).Scan(&baseCommit); err != nil || baseCommit != row.BaseCommit {
		return false
	}
	actual, fresh, err := ownership.ReserveGeneration(e.home, row.AttemptID)
	if err != nil || fresh || actual != row.Generation {
		return false
	}
	var steps []string
	if err := json.Unmarshal([]byte(row.LaunchSteps), &steps); err != nil || len(steps) == 0 {
		return false
	}
	expected, err := e.managedLaunchSteps()
	if err != nil || len(expected) != len(steps) {
		return false
	}
	for i := range steps {
		if steps[i] != expected[i] {
			return false
		}
	}
	dir := filepath.Join(ownership.AttemptDir(e.home, row.AttemptID), ownership.LaunchesSubdir)
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		return false
	}
	want, err := ownership.LaunchID(row.AttemptID, steps[0])
	if err != nil || entries[0].Name() != want || !entries[0].IsDir() {
		return false
	}
	launchDir, err := ownership.LaunchDir(e.home, row.AttemptID, steps[0])
	if err != nil {
		return false
	}
	decision, err := e.ownershipRecover(ctx, launchDir)
	if err != nil || decision != ownership.FencedDecision {
		return false
	}
	lock, err := ownership.Acquire(ctx, launchDir)
	if err != nil {
		return false
	}
	defer func() { _ = lock.Close() }()
	record, err := lock.Read()
	return err == nil && record.Phase == ownership.Fenced && record.Generation == row.Generation && record.Attempt == filepath.Base(launchDir) && strings.TrimSpace(record.Nonce) != ""
}

// admitFreshManagedAttempt is the one path that lets a genuinely new
// managed attempt dispatch its first step without waiting on
// proveManagedLaunches' proof — that function exists to decide whether
// a REPLAY is safe, and a brand-new attempt has nothing yet to replay.
// It is not self-authorization: every fact here is re-read fresh from
// durable, authenticated state (e.home, row's own bound generation and
// attempt/run IDs, this attempt's canonical first launch step), never
// trusted from the caller or from memory, and admission is granted
// only when ALL of the following hold at once:
//
//   - row is durably Managed, bound to a non-zero generation that
//     ownership.ReserveGeneration(e.home, row.AttemptID) itself still
//     agrees with (never freshly minted here — the caller already
//     reserved it before this is ever called);
//   - this Engine instance holds row.AttemptID's own exclusive,
//     cross-process claim (claimManaged/tryExecutorLock), so no
//     concurrent peer engine could be racing this same attempt;
//   - the canonical first launch step (managedLaunchSteps()[0]) has no
//     ownership evidence at all, and no other step does either — proof
//     that nothing has ever been dispatched for this attempt before
//     now, not merely that no Fenced record exists; and
//   - no DBOS workflow is already registered for row.AttemptID — this
//     really is the first RunWorkflow call for that workflow ID.
//
// Only StartFreshManaged calls this, synchronously, after
// bindManagedAttempt's own durable write and strictly before its own
// tdbos.RunWorkflow call. Plain Start never does, even when the
// Engine was opened WithManagedGeneration: that combination is left
// exactly as it was before this function existed — a managed,
// unadmitted attempt always parks at awaitAdmission, with only the
// existing proof-based path (AdmitManagedAttempt / Recover) able to
// admit it. Recover never calls this either: a missing-proof attempt
// found on reopen keeps parking at needs_reconcile (see Recover's own
// doc comment) — only StartFreshManaged's own caller, who is
// synchronously about to mint the attempt's first-ever workflow, may
// rely on this. A false return (with a nil error) is never itself an
// error: StartFreshManaged simply proceeds to RunWorkflow as before,
// and the existing awaitAdmission parking is the unchanged fallback.
func (e *Engine) admitFreshManagedAttempt(ctx context.Context, row attemptRow) (bool, error) {
	if !row.Managed || row.Generation == 0 {
		return false, nil
	}
	steps, err := e.managedLaunchSteps()
	if err != nil {
		return false, err
	}
	actual, fresh, err := ownership.ReserveGeneration(e.home, row.AttemptID)
	if err != nil {
		return false, err
	}
	if fresh || actual != row.Generation {
		return false, nil
	}
	if !e.claimManaged(row.AttemptID) {
		return false, nil
	}
	canonical, err := ownership.LaunchDir(e.home, row.AttemptID, steps[0])
	if err != nil {
		return false, err
	}
	// Lstat, never Stat: a dangling symlink is still evidence something
	// already exists here, exactly as AdmitStepLaunch treats it.
	if _, statErr := os.Lstat(canonical); statErr == nil {
		return false, nil
	} else if !os.IsNotExist(statErr) {
		return false, statErr
	}
	launchesDir := filepath.Join(ownership.AttemptDir(e.home, row.AttemptID), ownership.LaunchesSubdir)
	entries, err := os.ReadDir(launchesDir)
	if err != nil && !os.IsNotExist(err) {
		return false, err
	}
	if len(entries) != 0 {
		return false, nil // some other step already has evidence; not genuinely fresh
	}
	if _, err := tdbos.RetrieveWorkflow[attemptResult](e.ctx, row.AttemptID); err == nil {
		return false, nil // a workflow is already registered for this ID
	} else if !errors.Is(err, tdbos.ErrNonExistentWorkflow) {
		return false, err
	}
	e.admitted.Store(row.AttemptID, row.Generation)
	return true, nil
}

// DBOS Launch only auto-recovers this engine's unique executor ID. Claim each
// older executor before explicitly recovering its workflows; an active peer
// retains its lock through Close, so its PENDING rows are left untouched.
func (e *Engine) recoverInactiveExecutors() error {
	rows, err := e.db.Query("SELECT DISTINCT executor_id FROM workflow_status WHERE status = 'PENDING' AND executor_id IS NOT NULL AND executor_id <> ? AND (application_name = ? OR application_name IS NULL)", e.ctx.GetExecutorID(), appName)
	if err != nil {
		return fmt.Errorf("engine: list pending executors: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	var recoveryErr error
	for _, id := range ids {
		owner, acquired, err := tryExecutorLock(e.home, id)
		if err != nil {
			return err
		}
		if !acquired {
			continue
		}
		// The exported DBOS recovery call accepts executor IDs, but not an
		// application version. It moves every pending version of an executor.
		// Hold the executor lock while checking the complete eligible set.
		pending, queryErr := e.db.Query("SELECT workflow_uuid, application_version FROM workflow_status WHERE status = 'PENDING' AND executor_id = ? AND (application_name = ? OR application_name IS NULL)", id, appName)
		if queryErr != nil {
			return errors.Join(queryErr, unlockExecutor(owner))
		}
		var incompatible string
		for pending.Next() {
			var workflowID string
			var version sql.NullString
			if queryErr = pending.Scan(&workflowID, &version); queryErr != nil {
				break
			}
			if !version.Valid || version.String != e.ctx.GetApplicationVersion() {
				incompatible = workflowID
			}
		}
		if queryErr == nil {
			queryErr = pending.Err()
		}
		queryErr = errors.Join(queryErr, pending.Close())
		if queryErr != nil {
			return errors.Join(queryErr, unlockExecutor(owner))
		}
		if incompatible != "" {
			recoveryErr = errors.Join(recoveryErr, fmt.Errorf("engine: incompatible pending workflow %s on executor %s; recovery left pending", incompatible, id))
			if err := unlockExecutor(owner); err != nil {
				return errors.Join(recoveryErr, err)
			}
			continue
		}
		_, err = tdbos.RecoverWorkflows[attemptResult](e.ctx, []string{id})
		closeErr := unlockExecutor(owner)
		if err != nil || closeErr != nil {
			return errors.Join(err, closeErr)
		}
	}
	return recoveryErr
}

// ErrFreshManagedStartNotManaged means StartFreshManaged was called on
// an Engine not opened WithManagedGeneration.
var ErrFreshManagedStartNotManaged = errors.New("engine: StartFreshManaged requires an Engine opened WithManagedGeneration")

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
//
// A managed attempt (WithManagedGeneration) that Start alone writes is
// left exactly as before this package's fresh-start activation: it
// still parks at awaitAdmission until the existing proof-based path
// (AdmitManagedAttempt / Recover) admits it. Start itself never calls
// admitFreshManagedAttempt — only StartFreshManaged's own, separate
// entry point does.
func (e *Engine) Start(ctx context.Context, runID string, attempt core.Attempt, gate string) error {
	return e.start(ctx, runID, attempt, gate, false)
}

// StartFreshManaged is Factory #100's narrowly scoped entry point for a
// genuinely new managed attempt's one and only first dispatch: the one
// case proveManagedLaunches' replay-safety proof can never decide,
// because a brand-new attempt has nothing yet to replay. It requires
// this Engine to have been opened WithManagedGeneration
// (ErrFreshManagedStartNotManaged otherwise) and otherwise behaves
// exactly like Start, except that — strictly before its own
// tdbos.RunWorkflow call — it also calls admitFreshManagedAttempt,
// which performs the full, authenticated verification described on its
// own doc comment (durable generation match, this Engine's own
// exclusive cross-process claim, zero pre-existing ownership evidence,
// no already-registered DBOS workflow) before ever admitting anything.
// There is no boolean flag or external call that can grant admission
// here on its own: every fact is re-checked from durable state inside
// admitFreshManagedAttempt itself, and a failed check is never an
// error — the attempt simply falls back to Start's own, unchanged
// awaitAdmission parking. Calling this a second time for an attempt
// already bound (by this call or any other) fails at the same
// bindManagedAttempt conflict Start itself would hit — there is no
// separate "retry" path here that could re-admit a stale or duplicate
// attempt.
func (e *Engine) StartFreshManaged(ctx context.Context, runID string, attempt core.Attempt, gate string) error {
	if e.managedGeneration == 0 {
		return ErrFreshManagedStartNotManaged
	}
	return e.start(ctx, runID, attempt, gate, true)
}

func (e *Engine) start(ctx context.Context, runID string, attempt core.Attempt, gate string, admitFresh bool) error {
	e.startsMu.Lock()
	if e.closing {
		e.startsMu.Unlock()
		return ErrEngineClosing
	}
	startDone := make(chan struct{})
	e.activeStarts[startDone] = struct{}{}
	e.startsMu.Unlock()
	defer func() {
		e.startsMu.Lock()
		delete(e.activeStarts, startDone)
		close(startDone)
		e.startsMu.Unlock()
	}()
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
	if e.managedGeneration != 0 {
		actual, fresh, err := ownership.ReserveGeneration(e.home, attemptID)
		if err != nil {
			return err
		}
		if fresh || actual != e.managedGeneration {
			return fmt.Errorf("%w: attempt %s", ErrManagedAttemptGenerationMismatch, attemptID)
		}
		if err := e.bindManagedAttempt(ctx, row, e.managedGeneration); err != nil {
			return err
		}
		row.Managed = true
		row.Generation = e.managedGeneration
	} else {
		touched, err := e.saveAttemptRow(ctx, row)
		if err != nil {
			return err
		}
		if !touched {
			return fmt.Errorf("%w: attempt %s", ErrManagedAttemptConflict, attemptID)
		}
	}
	if e.onIntentRecorded != nil {
		if err := e.onIntentRecorded(runID, attemptID); err != nil {
			return err
		}
	}
	if err := e.ensureRunning(ctx, runID); err != nil {
		return err
	}
	if err := e.ensureLaunched(); err != nil {
		return err
	}

	if admitFresh && row.Managed {
		// Only StartFreshManaged sets admitFresh. See
		// admitFreshManagedAttempt's own doc comment for the exact,
		// authenticated conditions this requires; a false return is not
		// an error and leaves the attempt to park via awaitAdmission,
		// unchanged — exactly what plain Start always does.
		if _, err := e.admitFreshManagedAttempt(ctx, row); err != nil {
			return err
		}
	}

	ch := e.registerWaiter(attemptID)
	defer e.waiters.Delete(attemptID)

	handle, err := tdbos.RunWorkflow(e.ctx, e.runAttempt, attemptInput{AttemptID: attemptID}, tdbos.WithWorkflowID(attemptID))
	if err != nil {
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
	if err := e.ensureLaunched(); err != nil {
		return err
	}
	if done, err := e.reportIfTerminal(attemptID); err != nil {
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
	case <-time.After(2 * time.Second):
		// Launch's own recovery goroutine has not reached a wait point or
		// a terminal state yet within this bound; the caller (or a later
		// WaitForEvent/Recover call) can observe the run's eventual state
		// through core.Store instead of this call blocking indefinitely.
		return fmt.Errorf("engine: wait for event on run %s attempt %s: timed out waiting for a durable checkpoint", runID, attemptID)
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

// AdmitManagedAttempt admits only a claimed attempt whose durable launch
// evidence and generation match its bound row.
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
	if !e.claimManaged(attemptID) || !e.proveManagedLaunches(ctx, row) {
		return fmt.Errorf("%w: attempt %s", ErrManagedAttemptUnproven, attemptID)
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
	// context (beginStepExec/stepExecs) before touching DBOS at all, and
	// wait for runStep to actually return. DBOS's own CancelWorkflow does
	// not reliably propagate into an in-process, actively executing
	// step's context when the workflow has no deadline configured (ours
	// never do) — so this package tracks and cancels its own context for
	// an in-flight step, never relying on DBOS to do it. This is
	// in-process only: it has no effect on a step executing in a
	// different process.
	if v, ok := e.stepExecs.Load(string(attempt.ID)); ok {
		if se, ok := v.(*stepExecution); ok {
			se.cancel()
			<-se.done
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

// Recover is called at process startup, before serving requests. It Launches
// DBOS, claims inactive executors' PENDING workflows, and starts a fresh workflow, with the same
// WithWorkflowID dedup Start itself uses, for any attempt this package's
// own bookkeeping still has a row for but that has no DBOS workflow at
// all — the case where Start (or a prior Recover) recorded intent but was
// killed before ever calling RunWorkflow. With zero unfinished attempts
// recorded, this is just the Launch call, which returns in well under a
// second (AC4).
//
// Before touching any managed, unadmitted attempt, Recover first asks the
// verified ownership layer (ownership.Recover, over the launch directory
// its own real launch reserved) whether that attempt's launch evidence
// proves replay is safe. Only a launch that never crossed authorization
// (ownership.FencedDecision) admits it, in this process only, exactly as
// AdmitManagedAttempt would; any other answer -- including no evidence at
// all, a live launch still outstanding, or a lock this call cannot
// acquire -- changes nothing here, so the attempt stays parked (a workflow
// with no DBOS record yet is moved to needs_reconcile below; one already
// mid-flight keeps parking itself at its own awaitAdmission call). Nothing
// here ever signals the attempt or its process: admitting only lets the
// existing replay path proceed on its own.
func (e *Engine) Recover(ctx context.Context) error {
	if err := e.ensureLaunched(); err != nil {
		return err
	}
	if err := e.recoverInactiveExecutors(); err != nil {
		return err
	}

	rows, err := e.listAttempts(ctx)
	if err != nil {
		return err
	}
	known := make(map[string]bool, len(rows))
	for _, row := range rows {
		known[row.AttemptID] = true
		run, err := e.getRun(ctx, row.RunID)
		if err != nil {
			return err
		}
		if run.State.IsTerminal() {
			continue
		}

		if row.Managed && !e.isAttemptAdmittedNow(row.AttemptID) {
			if e.hasClaim(row.AttemptID) && e.proveManagedLaunches(ctx, row) {
				e.admitted.Store(row.AttemptID, row.Generation)
			}
		}

		if _, err := tdbos.RetrieveWorkflow[attemptResult](e.ctx, row.AttemptID); err != nil {
			if !errors.Is(err, tdbos.ErrNonExistentWorkflow) {
				return err
			}
			if row.Managed && !e.isAttemptAdmittedNow(row.AttemptID) {
				if err := e.markNeedsReconcile(ctx, row.RunID); err != nil {
					return err
				}
				continue
			}
			if err := e.ensureRunning(ctx, row.RunID); err != nil {
				return err
			}
			if _, werr := tdbos.RunWorkflow(e.ctx, e.runAttempt, attemptInput{AttemptID: row.AttemptID}, tdbos.WithWorkflowID(row.AttemptID)); werr != nil {
				return werr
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
		if row.Decided && !row.Delivered {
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

// beginStepExec starts tracking attemptID's one in-flight step
// execution, returning a context Cancel can cancel independently of
// DBOS's own workflow context, plus a cleanup func the caller must defer
// to stop tracking it and signal that the step has returned (fix round
// 4, issue 2).
func (e *Engine) beginStepExec(attemptID string) (context.Context, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	token := &dispatchToken{attemptID: attemptID}
	ctx = context.WithValue(ctx, dispatchTokenKey{}, token)
	se := &stepExecution{cancel: cancel, done: make(chan struct{}), token: token, ctx: ctx}
	e.stepExecs.Store(attemptID, se)
	return ctx, func() {
		e.stepExecs.Delete(attemptID)
		close(se.done)
	}
}

func (e *Engine) registerWaiter(attemptID string) chan waitSignal {
	ch := make(chan waitSignal, 2)
	e.waiters.Store(attemptID, ch)
	if e.onWaitRegistered != nil {
		e.onWaitRegistered(attemptID)
	}
	return ch
}

func (e *Engine) signalWaiter(attemptID string, s waitSignal) {
	if e.onWaitSignalDone != nil {
		defer e.onWaitSignalDone(attemptID, s)
	}
	if e.onWaitSignal != nil {
		e.onWaitSignal(attemptID, s)
	}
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
