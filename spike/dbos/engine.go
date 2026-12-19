// Package dbos implements harness.Engine (spike/harness/engine.go) backed by
// DBOS Transact Go v1.11.0 on SQLite, registered under the name "dbos" so
// spike/cmd/recovery -engine=dbos runs it. See
// plans/261219-6-dbos-engine-spike/design.md for the mapping this file
// follows between DBOS primitives and the Engine interface's four methods.
package dbos

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	tdbos "github.com/dbos-inc/dbos-transact-golang/dbos"
	_ "github.com/dbos-inc/dbos-transact-golang/dbos/driver/sqlite" // registers the "sqlite" database/sql driver name Config.SQLiteSystemDB needs
	"github.com/onrise-factory/runtime/spike/harness"
)

// appName is DBOS Config.AppName: required, and must match
// `^[a-z0-9-_]{3,256}$`.
const appName = "onrise-p0-06-dbos-spike"

// pinnedApplicationVersion is the ApplicationVersion every version_*.go file
// except version_defaultappversion.go configures (owner decision 2a):
// pinning it explicitly keeps a "v1 -> v2" rebuild (AC3/AC4) one DBOS
// application version, so Launch()'s version-skip-on-recovery behavior
// (research.md §2, "Behaviour on upgrade") never gets in the way of testing
// DBOS's actual upgrade-recovery story.
const pinnedApplicationVersion = "onrise-p0-06-dbos-spike-v1"

// approvalTopic is the Recv/Send topic every attempt's workflow uses. One
// topic is enough: each attempt is its own DBOS workflow ID
// (dbos.WithWorkflowID(run.AttemptID)), so a decision sent to that ID can
// never be mistaken for a different attempt's.
const approvalTopic = "approval"

// approvalRecvTimeout is passed to dbos.Recv in place of a literal 0.
// design.md describes "ctx.Recv[ApprovalDecision](ctx, topic, 0) (no
// timeout: a real approval can take arbitrarily long)", but DBOS's own
// Recv computes its wait deadline as time.Now().Add(timeout)
// (dbos/workflow.go's recordDeadline) and then waits via
// context.WithDeadline(ctx, deadline) (sysdb's notificationWait): a
// timeout of exactly 0 yields a deadline in the past the instant Wait
// runs, so Recv times out immediately instead of waiting at all --
// confirmed by reading dbos-transact-golang@v1.11.0's source, not assumed.
// A 100-year duration is this engine's practical stand-in for "no
// timeout", since the package exposes no literal infinite-wait sentinel.
const approvalRecvTimeout = 100 * 365 * 24 * time.Hour

func init() {
	harness.Register("dbos", func() harness.Engine { return &dbosEngine{} })
}

// dbosEngine implements harness.Engine. It carries no state of its own: all
// per-attempt state lives on disk (env.Home, the fake GitHub log) or in
// DBOS's own SQLite file, per the Engine interface's own contract that
// Resume recovers using only that state, never anything held in memory
// across Engine method calls -- consistent with every real call to Start,
// Resume, Approve or Cancel running in its own fresh OS process
// (spike/cmd/recovery's child dispatch; design.md "Process model").
type dbosEngine struct{}

// attemptInput is the workflow's checkpointed input. DBOS requires P to be
// JSON-serializable, which *harness.Env (full of func closures) is not, so
// input carries only what must survive a literal JSON round trip: the
// attempt ID (= the workflow ID) and the worktree's base commit. Everything
// else the workflow function needs -- env, the RunSpec for the GitHub
// marker -- is looked up from this process's own side registry
// (attemptRegistry), populated fresh before Launch()/RunWorkflow runs it in
// every process, including a resumed one.
type attemptInput struct {
	AttemptID  string
	BaseCommit string
}

// attemptResult is the workflow's checkpointed return value.
type attemptResult struct {
	Done bool
}

// attemptContext is what runAttempt needs beyond its checkpointed input.
type attemptContext struct {
	env *harness.Env
	run harness.RunSpec
}

var attemptRegistry sync.Map // map[string]attemptContext

func registerAttempt(env *harness.Env, run harness.RunSpec) {
	attemptRegistry.Store(run.AttemptID, attemptContext{env: env, run: run})
}

func loadAttempt(attemptID string) (attemptContext, bool) {
	v, ok := attemptRegistry.Load(attemptID)
	if !ok {
		return attemptContext{}, false
	}
	return v.(attemptContext), true //nolint:forcetypeassert // attemptRegistry only ever stores attemptContext, via registerAttempt
}

// waitSignal is sent exactly once per attempt from runAttempt's own
// goroutine: the one thing Start/Resume need that DBOS's own status table
// cannot give them (research.md §2, "What the harness needs that DBOS does
// not give for free", item 4) -- whether this process's own execution of
// the workflow reached K5 and is now durably waiting for approval, or
// finished (successfully or not) before ever getting there.
type waitSignal struct {
	waitingApproval bool
}

var waiters sync.Map // map[string]chan waitSignal

// registerWaiter's channel is buffered for 2: runAttempt sends at most
// twice per process (once on reaching K5/waiting_approval, once, via its
// unconditional defer, on returning -- see signalWaiter), and both sends
// must always succeed without blocking or racing a reader that has not
// drained the first value yet (Resume's own "wait briefly for a second
// signal" logic depends on neither send ever being dropped).
func registerWaiter(attemptID string) chan waitSignal {
	ch := make(chan waitSignal, 2)
	waiters.Store(attemptID, ch)
	return ch
}

// recvWatchOutcome is watchForRecvAndAnnounceK5's one result, handed back
// over a channel to runAttempt's own goroutine.
type recvWatchOutcome struct {
	// parked is true once this attempt's "DBOS.sleep" step checkpoint was
	// observed -- Recv genuinely parked in its receive wait, and K5 has
	// (if err is nil) already been announced because of it.
	parked bool
	// err is any error from env.Status/env.Announce, set only when parked
	// is true: that is the only case this function calls either.
	err error
}

// watchForRecvAndAnnounceK5 runs on its own goroutine, concurrently with
// runAttempt's own goroutine blocking directly inside tdbos.Recv (kept
// there, unlike an earlier version of this fix, specifically so
// Shutdown's own handling of an in-flight, DBOS-tracked workflow
// invocation is exactly what it was before this review round: moving the
// actual Recv call itself onto a second, DBOS-untracked goroutine made
// TestApprove_ThenResume_WorkflowCompletes flaky under go test -count=10,
// 6/10 failing with the workflow recorded ERROR instead of the graceful
// cancel-and-recover DBOS already does when Shutdown interrupts Recv on
// its own tracked goroutine -- confirmed by reverting only that one
// change and re-running the same test 15/15 clean).
//
// This goroutine only reads (GetWorkflowSteps) and, at most once, calls
// env.Status/env.Announce -- nothing Shutdown needs to wait for the way
// it waits for the workflow's own tracked goroutine, so it cannot
// reintroduce that race.
//
// The poll interval is 20ms, not something much shorter: a 2ms interval
// reliably deadlocked go test -count=8 within a handful of iterations --
// GetWorkflowSteps's own read contended with recordDeadline's write
// transaction tightly enough to starve the writer's SQLITE_BUSY retries
// indefinitely (confirmed via a goroutine dump: the writer's
// sysdb.WaitForRetry never returned while this poll loop kept re-reading
// every 2ms). 20ms gives the writer's retries real gaps to succeed in,
// confirmed stable across repeated go test -count runs.
//
// It polls for dbos-transact-golang@v1.11.0's own "DBOS.sleep" step
// checkpoint: Recv's recordDeadline commits that step -- via a
// transaction that returns before the real blocking wait begins -- in
// every case except the one where a message is already pending the
// instant Recv runs (dbos/workflow.go:4400-4407 defines recordDeadline;
// :4432-4439 shows the non-suspend path calling it only when
// `!waiter.Pending`, i.e. skipping it entirely on that one fast path).
// Once seen, K5 is announced -- DBOS's own durable state now proves the
// receive wait was genuinely entered before this call's own blocking
// ack-wait begins, the one place the harness can kill the process.
//
// If stop is closed first (runAttempt's own Recv call already returned,
// on the fast-pending-message path above, without that checkpoint ever
// appearing), this returns {} without ever touching env: there was no
// genuine wait to announce K5 for.
func watchForRecvAndAnnounceK5(home string, env *harness.Env, attemptID string, stop <-chan struct{}) recvWatchOutcome {
	// A separate tdbos.Client, never the workflow's own ctx: GetWorkflowSteps
	// called through a workflow-tracked Context is itself recorded as the
	// next step in that workflow's own deterministic step sequence (not a
	// side-channel read, as its own name might suggest) -- confirmed the
	// hard way, via "DBOS Error UnexpectedStep: ... function
	// DBOS.getWorkflowSteps was recorded when ... was expected. Check that
	// your workflow is deterministic" on a recovered replay, once this
	// polling loop's own call raced the real Recv call for the next step
	// ID. A Client triggers no recovery and keeps no workflow registry
	// (see newClient's own doc), so calls through it are never attributed
	// to any workflow's step sequence.
	client, cleanup, err := newClient(home)
	if err != nil {
		// Can't observe DBOS's own state at all; fail closed -- report
		// "never parked" rather than guess, so runAttempt's own Recv
		// result (on the main goroutine, unaffected by this) is what
		// actually decides the workflow's outcome.
		return recvWatchOutcome{}
	}
	defer cleanup()

	for {
		steps, err := tdbos.GetWorkflowSteps(client, attemptID, tdbos.WithStepsLoadOutput(false))
		if err == nil {
			for _, s := range steps {
				if s.StepName == "DBOS.sleep" {
					if serr := env.Status("waiting_approval"); serr != nil {
						return recvWatchOutcome{parked: true, err: serr}
					}
					if serr := env.Announce(harness.KillPoint("K5")); serr != nil {
						return recvWatchOutcome{parked: true, err: serr}
					}
					signalWaiter(attemptID, waitSignal{waitingApproval: true})
					return recvWatchOutcome{parked: true}
				}
			}
		}
		select {
		case <-stop:
			return recvWatchOutcome{}
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func signalWaiter(attemptID string, s waitSignal) {
	v, ok := waiters.Load(attemptID)
	if !ok {
		return
	}
	ch := v.(chan waitSignal) //nolint:forcetypeassert // waiters only ever stores chan waitSignal, via registerWaiter
	select {
	case ch <- s:
	default:
		// Already signaled once for this attempt in this process (e.g. the
		// unconditional defer in runAttempt firing after an explicit
		// mid-function signal already landed): harmless, the first signal
		// is the one Start/Resume are waiting on.
	}
}

// openSQLiteSystemDB opens dbPath the same way
// dbos-transact-golang@v1.11.0's own OpenSQLitePool does for a DSN it
// manages itself (dbos/internal/sysdb/sqlite_pool.go:112-153): WAL
// journaling, a 5s busy_timeout, foreign keys on, NORMAL synchronous, and
// immediate write-lock acquisition, all as DSN params so every connection
// in the pool inherits them (modernc.org/sqlite applies `_pragma=...` and
// `_txlock=...` per connection; database/sql has no connection-init
// hook). None of this happens when the caller supplies its own
// *sql.DB via Config.SQLiteSystemDB, confirmed by reading
// newSqliteSystemDatabase (sqlite_pool.go:162-183): it takes the handle
// as-is and never configures it. Review finding (round 2, issue 1): a
// goroutine polling GetWorkflowSteps concurrently with Recv's own
// recordDeadline write, over a connection opened with none of this,
// reliably deadlocked (a reader loop starving the writer's SQLITE_BUSY
// retries indefinitely -- confirmed via a goroutine dump) or, at a wider
// poll interval, still intermittently failed workflows outright under
// contention neither DBOS's own application-level retries nor its
// 0-second default busy_timeout could absorb. Applying this same
// configuration to every *sql.DB this package opens made that
// contention go away at the SQLite level instead of papering over it by
// tuning the poll interval alone.
func openSQLiteSystemDB(dbPath string) (*sql.DB, error) {
	dsn := dbPath + "?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("opening %s: %w", dbPath, err)
	}
	// journal_mode=WAL is database-wide, not per-connection, and
	// switching to it needs a lock a concurrent opener could briefly
	// hold -- matching applySQLitePragmas's own retry for exactly that
	// (sqlite_pool.go:277-300), rather than a DSN _pragma param, which
	// would otherwise only take effect on the next connection, not this
	// first write.
	const maxAttempts = 20
	var execErr error
	for i := 0; i < maxAttempts; i++ {
		if _, execErr = db.Exec("PRAGMA journal_mode = WAL"); execErr == nil {
			return db, nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = db.Close()
	return nil, fmt.Errorf("setting journal_mode=WAL on %s: %w", dbPath, execErr)
}

// newContext opens home's dbos.sqlite handle and builds (but does not
// launch) a DBOS Context over it, registering this package's one workflow
// function. Splitting "build" from "Launch" lets Start/Resume register the
// attempt's env/waiter (registerAttempt/registerWaiter) before Launch()
// can possibly recover a PENDING workflow for this attempt and invoke
// runAttempt. The returned cleanup must run before this process exits:
// a test calling this more than once in one process must not leak DBOS's
// background goroutines across calls (go test -race).
// applicationVersionPath is where newContext records the ApplicationVersion
// this process's own DBOS Context actually computed/runs with -- review
// finding (round 2, issue 2): owner decision 2a's v1/v2 comparison must
// come from the real recovery binaries themselves, not a separate helper
// executable that merely proves two *values* differ. Every newContext call
// (both Start's and Resume's) overwrites this file with its own ctx's
// value, so a test must read it right after the specific binary it cares
// about ran, before a later binary's own newContext call overwrites it.
func applicationVersionPath(home string) string {
	return filepath.Join(home, "application_version.txt")
}

// dbosLogPath is where newContext points DBOS's own slog.Logger, at Debug
// level -- the default Config.Logger only logs at Info
// (dbos-transact-golang@v1.11.0 dbos/dbos.go:154-155), which never prints
// Launch's own recovery outcome ("Recovered pending workflows" vs. "No
// pending workflows to recover", dbos/dbos.go:1067-1071): the two lines
// that, read back from here, state in DBOS's own words whether this
// process's Launch() found anything of its own ApplicationVersion to
// recover.
func dbosLogPath(home string) string {
	return filepath.Join(home, "dbos.log")
}

func writeApplicationVersion(home, version string) error {
	return os.WriteFile(applicationVersionPath(home), []byte(version), 0o600) //nolint:gosec // home is a harness-controlled ONRISE_HOME-shaped directory, never external input
}

func newContext(home string) (tdbos.Context, func(), error) {
	dbPath := filepath.Join(home, "dbos.sqlite")
	db, err := openSQLiteSystemDB(dbPath)
	if err != nil {
		return nil, nil, err
	}

	logFile, err := os.OpenFile(dbosLogPath(home), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // home is a harness-controlled ONRISE_HOME-shaped directory, never external input
	if err != nil {
		_ = db.Close()
		return nil, nil, fmt.Errorf("opening %s: %w", dbosLogPath(home), err)
	}
	logger := slog.New(slog.NewTextHandler(logFile, &slog.HandlerOptions{Level: slog.LevelDebug}))

	ctx, err := tdbos.NewContext(context.Background(), tdbos.Config{
		AppName:            appName,
		SQLiteSystemDB:     db,
		ApplicationVersion: applicationVersionOverride,
		Logger:             logger,
	})
	if err != nil {
		_ = logFile.Close()
		_ = db.Close()
		return nil, nil, fmt.Errorf("dbos.NewContext: %w", err)
	}

	if err := writeApplicationVersion(home, ctx.GetApplicationVersion()); err != nil {
		_ = logFile.Close()
		_ = db.Close()
		return nil, nil, err
	}

	tdbos.RegisterWorkflow(ctx, runAttempt)

	cleanup := func() {
		_ = tdbos.Shutdown(ctx, 10*time.Second)
		_ = db.Close()
		_ = logFile.Close()
	}
	return ctx, cleanup, nil
}

// newClient opens home's dbos.sqlite as a DBOS Client (dbos.NewClient), not
// a launched Context: Approve and Cancel need only Send/CancelWorkflow, and
// a Client needs no Launch() at all (its own doc: "every Client operation
// ... works without launching the DBOS runtime"). This is a deliberate
// change from design.md's suggestion to reuse the same newContext+Launch()
// helper every method uses: this package's own workflow function is
// registered with that Context, so its Launch() would also try to recover
// this attempt's still-PENDING workflow as a side effect, starting a second,
// abandoned goroutine in Approve's/Cancel's own process that reaches the
// same env.Announce/env.Status calls Start's or Resume's goroutine already
// uses on the very same fd-3 pipe -- a real risk of interleaved or
// duplicated kill-point announcements this design never needs to run. A
// Client has no workflow registry and triggers no recovery, so it cannot.
func newClient(home string) (tdbos.Client, func(), error) {
	dbPath := filepath.Join(home, "dbos.sqlite")
	db, err := openSQLiteSystemDB(dbPath)
	if err != nil {
		return nil, nil, err
	}

	client, err := tdbos.NewClient(context.Background(), tdbos.ClientConfig{
		AppName:        appName,
		SQLiteSystemDB: db,
	})
	if err != nil {
		_ = db.Close()
		return nil, nil, fmt.Errorf("dbos.NewClient: %w", err)
	}

	cleanup := func() {
		_ = tdbos.Shutdown(client, 10*time.Second)
		_ = db.Close()
	}
	return client, cleanup, nil
}

// runAttempt is this package's one registered workflow function, run on
// DBOS's own internal goroutine for a fresh Start, and re-run from its last
// checkpoint on every Resume that finds this workflow still PENDING
// (research.md §2, "Recovery after restart"). Every env.Announce/env.Status
// call here runs on that same goroutine, synchronously, per Assumption 5;
// K2/K3's calls run inside the agent step's RunAsStep closure and K4's
// inside the comment step's, per Assumption 4's explicit exception to the
// general rule against announcing from inside a step (research.md's
// "Consequence" paragraph) -- each reports a fact (the agent now running,
// the worktree edit now committed, GitHub having accepted the comment)
// already true on disk regardless of whether DBOS's own checkpoint for that
// step has landed yet.
func runAttempt(ctx tdbos.Context, input attemptInput) (attemptResult, error) {
	ac, ok := loadAttempt(input.AttemptID)
	if !ok {
		return attemptResult{}, fmt.Errorf("dbos: no registered attempt context for %s (recovered in a process that never called registerAttempt)", input.AttemptID)
	}
	env, run := ac.env, ac.run

	defer signalWaiter(input.AttemptID, waitSignal{})

	if _, err := tdbos.RunAsStep(ctx, func(context.Context) (string, error) {
		return runAgentStep(env, input.BaseCommit)
	}); err != nil {
		return attemptResult{}, err
	}

	if commentStepEnabled {
		if _, err := tdbos.RunAsStep(ctx, func(context.Context) (string, error) {
			return postCommentStep(env, run)
		}); err != nil {
			return attemptResult{}, err
		}
	}

	// Review finding (round 2): Announce("K5") must fire only once DBOS
	// has durably recorded that this workflow is actually in the receive
	// wait, not merely "about to call Recv" -- a kill landing in
	// Announce's own blocking ack-wait (the only place this process can
	// be killed) must always land strictly after that durable record
	// exists, so a test reading DBOS's own stored state back after the
	// kill can confirm it. Recv itself stays right here, on this
	// goroutine (the one DBOS directly tracks as this workflow's
	// execution); watchForRecvAndAnnounceK5 runs on a separate goroutine
	// that only observes DBOS's own tables and, at most once, announces
	// -- see that function's doc for why Recv could not simply move
	// there instead.
	watchStop := make(chan struct{})
	watchResult := make(chan recvWatchOutcome, 1)
	go func() {
		watchResult <- watchForRecvAndAnnounceK5(env.Home, env, input.AttemptID, watchStop)
	}()

	_, recvErr := tdbos.Recv[harness.ApprovalDecision](ctx, approvalTopic, approvalRecvTimeout)
	close(watchStop)
	if w := <-watchResult; w.err != nil {
		return attemptResult{}, w.err
	}
	if recvErr != nil {
		return attemptResult{}, recvErr
	}

	if _, err := tdbos.RunAsStep(ctx, func(context.Context) (string, error) {
		return "", postApprovalStep(env)
	}); err != nil {
		return attemptResult{}, err
	}

	return attemptResult{Done: true}, nil
}

// postApprovalStep runs after Recv returns successfully: the one place in
// this workflow where version-differentiated code genuinely executes
// after approval (review finding: AC3's upgrade test must observe which
// version's code ran a step after approval, not before it -- see
// version_v1.go/version_v2.go's postApprovalExtra). It writes under
// env.Home, never env.WorktreeDir: Resume's own rule 3 (this file's own
// doc) already reset the worktree to its recorded base/result commit
// before runAttempt ever runs again, and Engine.Resume's godoc guarantees
// that commit stays the worktree's state -- a step that wrote into the
// worktree without committing (the regression this replaced) would leave
// it dirty relative to that recorded commit the moment this step's
// checkpoint, once written, is never replayed again.
func postApprovalStep(env *harness.Env) error {
	return postApprovalExtra(env.Home)
}

// Start begins a new run: see harness.Engine.Start's godoc for the ordering
// this must uphold. The worktree-init and base-commit recording happen
// before NewContext even exists for this attempt, so K1 is never a DBOS
// step (Assumption 3: DBOS's tables never replace the engine-neutral files
// CheckI1-CheckI5 read). Start does not block on the workflow's eventual
// GetResult: a real approval can arrive in a much later process, so the
// only thing Start can safely wait for is "reached K5" (see runAttempt) or
// "finished some other way first" -- design.md's "Why Start must not block
// on GetResult".
func (e *dbosEngine) Start(_ context.Context, env *harness.Env, run harness.RunSpec) error {
	baseCommit, err := initWorktreeRepo(env.WorktreeDir)
	if err != nil {
		return err
	}
	if err := harness.RecordCommits(env.Home, baseCommit, ""); err != nil {
		return err
	}
	if err := env.Announce(harness.KillPoint("K1")); err != nil {
		return err
	}

	dctx, cleanup, err := newContext(env.Home)
	if err != nil {
		return err
	}
	defer cleanup()

	registerAttempt(env, run)
	defer attemptRegistry.Delete(run.AttemptID)
	ch := registerWaiter(run.AttemptID)
	defer waiters.Delete(run.AttemptID)

	if err := dctx.Launch(); err != nil {
		return err
	}

	handle, err := tdbos.RunWorkflow(dctx, runAttempt, attemptInput{AttemptID: run.AttemptID, BaseCommit: baseCommit}, tdbos.WithWorkflowID(run.AttemptID))
	if err != nil {
		return err
	}

	sig := <-ch
	if sig.waitingApproval {
		return nil
	}
	// The workflow finished (successfully or not) before ever reaching K5,
	// in this very process: GetResult on an already-finished workflow
	// returns immediately, never blocking on some later process's Send.
	_, err = handle.GetResult()
	return err
}

// Resume continues a run from only on-disk state: see
// harness.Engine.Resume's godoc. It must never repeat an external effect on
// replay -- DBOS's own step checkpoints already guarantee that for the
// agent spawn and the comment POST (Assumption 3's division of labor: DBOS
// replaces the hand-rolled idempotency stub used, not the engine-neutral
// bookkeeping files it still writes) -- and must return the worktree to its
// recorded base or result commit before anything else (rule 3).
func (e *dbosEngine) Resume(_ context.Context, env *harness.Env, run harness.RunSpec) error {
	if err := cleanupLeftoverProcesses(env.Home); err != nil {
		return err
	}

	base, result, err := harness.LoadCommits(env.Home)
	hasBase := true
	if err != nil {
		if !isNotExist(err) {
			return err
		}
		hasBase = false
	}
	if hasBase {
		target := base
		if result != "" {
			target = result
		}
		if err := resetWorktreeTo(env.WorktreeDir, env.Home, target); err != nil {
			return err
		}
	}

	dctx, cleanup, err := newContext(env.Home)
	if err != nil {
		return err
	}
	defer cleanup()

	registerAttempt(env, run)
	defer attemptRegistry.Delete(run.AttemptID)
	ch := registerWaiter(run.AttemptID)
	defer waiters.Delete(run.AttemptID)

	if err := dctx.Launch(); err != nil {
		return err
	}

	if !hasBase {
		// Start never got far enough to record even the base commit --
		// the very first kill point, before Start did anything else worth
		// recovering (mirrors spike/harness/stub's own reconcileWorktree
		// doc).
		return nil
	}

	if _, retrieveErr := tdbos.RetrieveWorkflow[attemptResult](dctx, run.AttemptID); retrieveErr != nil {
		if !errors.Is(retrieveErr, tdbos.ErrNonExistentWorkflow) {
			return retrieveErr
		}
		// Start was killed at K1, before it ever called RunWorkflow: no
		// workflow row exists for Launch's own recovery pass to find (it
		// only recovers rows that are already PENDING). Start one now,
		// exactly as Start itself would, from the base commit LoadCommits
		// already gave us above.
		handle, err := tdbos.RunWorkflow(dctx, runAttempt, attemptInput{AttemptID: run.AttemptID, BaseCommit: base}, tdbos.WithWorkflowID(run.AttemptID))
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

	// The workflow may already be terminal with nothing left to recover
	// (e.g. a prior Resume already drove it to completion): check before
	// waiting on a channel runAttempt will never signal again in this
	// process.
	if done, serr := reportIfTerminal(dctx, env, run.AttemptID); serr != nil {
		return serr
	} else if done {
		return nil
	}

	sig := <-ch
	if sig.waitingApproval {
		// The replay re-announced K5/waiting_approval unconditionally
		// (design.md: "each re-announced kill point is on a freshly wired
		// fd 3/fd 4 for this new process"), but that alone does not mean
		// Recv is genuinely parked: if an Approve already ran for this
		// attempt in an earlier process (the K6/K7 resume), Recv returns
		// immediately with the already-sent decision and the workflow
		// finishes moments later, in this very process. Wait briefly for
		// that second signal before concluding this is a real, open-ended
		// wait.
		select {
		case <-ch:
			return awaitTerminal(dctx, env, run.AttemptID)
		case <-time.After(500 * time.Millisecond):
			return nil
		}
	}

	// The workflow finished before ever reaching K5 (sig.waitingApproval
	// is false), in this process, moments ago (the defer in runAttempt
	// fired).
	return awaitTerminal(dctx, env, run.AttemptID)
}

// awaitTerminal polls reportIfTerminal briefly for DBOS's own bookkeeping
// to catch up with a workflow this process just watched finish, rather
// than assuming it already has the instant the workflow function returned.
func awaitTerminal(ctx tdbos.Context, env *harness.Env, attemptID string) error {
	deadline := time.Now().Add(2 * time.Second)
	for {
		done, serr := reportIfTerminal(ctx, env, attemptID)
		if serr != nil {
			return serr
		}
		if done {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("dbos: workflow %s did not reach a terminal status after completing", attemptID)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// reportIfTerminal checks attemptID's current DBOS status and, if it is one
// of the three terminal states, translates it to the running/waiting_approval/
// terminal vocabulary CheckI4 expects (recoveredStatuses, run.go:25-33) and
// reports it on fd 3 via env.Status -- bridging DBOS's own status table to
// fd 3, which has no DBOS equivalent (research.md §2, item 4). It is never
// used to report "waiting_approval": only the workflow's own code
// (runAttempt) can tell DBOS's single PENDING status apart from "blocked
// waiting at Recv", since DBOS does not distinguish the two without the
// commercial SuspendMode.
func reportIfTerminal(ctx tdbos.Context, env *harness.Env, attemptID string) (bool, error) {
	handle, err := tdbos.RetrieveWorkflow[attemptResult](ctx, attemptID)
	if err != nil {
		return false, err
	}
	st, err := handle.GetStatus()
	if err != nil {
		return false, err
	}
	switch st.Status {
	case tdbos.WorkflowStatusSuccess:
		return true, env.Status("succeeded")
	case tdbos.WorkflowStatusError:
		return true, env.Status("failed")
	case tdbos.WorkflowStatusCancelled:
		return true, env.Status("cancelled")
	default:
		return false, nil
	}
}

// Approve delivers one approval decision: see harness.Engine.Approve's
// godoc. It persists the decision via dbos.Send (durable at-least-once
// delivery to the waiting workflow's Recv topic -- "at-least-once" meaning
// Send itself may be called more than once for the same decision, e.g. a
// retried call or a repeated delivery across a process restart), then
// applies it -- RecordApprovalCounted, the engine-neutral record CheckI3
// reads -- exactly once, before announcing K6, matching the
// persist-then-apply-then-announce order the godoc requires. The godoc is
// explicit that a decision already counted for this gate+attempt+approver
// "must never be recorded again, including on a later Resume for the same
// decision": checking harness.ApprovalCounted first is what makes a second
// delivery of the identical decision a no-op for the counted-approvals
// file, even though Send itself still runs every time (Send's own
// at-least-once delivery is idempotent on DBOS's side by topic+workflow ID,
// so resending an already-delivered decision is harmless).
func (e *dbosEngine) Approve(_ context.Context, env *harness.Env, decision harness.ApprovalDecision) error {
	client, cleanup, err := newClient(env.Home)
	if err != nil {
		return err
	}
	defer cleanup()

	if err := tdbos.Send(client, decision.Attempt, decision, approvalTopic); err != nil {
		return err
	}

	counted, err := harness.ApprovalCounted(env.Home, decision.Gate, decision.Attempt, decision.Approver)
	if err != nil {
		return err
	}
	if !counted {
		if err := harness.RecordApprovalCounted(env.Home, decision); err != nil {
			return err
		}
	}
	return env.Announce(harness.KillPoint("K6"))
}

// Cancel stops an in-progress run: see harness.Engine.Cancel's godoc. It
// announces K7 first -- cancel is in progress, not finished -- then calls
// dbos.CancelWorkflow (marks the row CANCELLED; does not itself stop the
// fakeagent's OS process, research.md §2's "Cancel" row), then sweeps
// procs.json for anything still running, same as Resume's own leftover-
// process cleanup.
func (e *dbosEngine) Cancel(_ context.Context, env *harness.Env, run harness.RunSpec) error {
	if err := env.Announce(harness.KillPoint("K7")); err != nil {
		return err
	}

	client, cleanup, err := newClient(env.Home)
	if err != nil {
		return err
	}
	defer cleanup()

	if err := tdbos.CancelWorkflow(client, run.AttemptID); err != nil {
		return err
	}
	return cleanupLeftoverProcesses(env.Home)
}
