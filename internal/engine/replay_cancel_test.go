package engine_test

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tdbos "github.com/dbos-inc/dbos-transact-golang/dbos"
)

// This file is test-only characterization of dbos-transact-golang@v1.11.0's
// own replay contract, for onrise-factory/factory#100's gate 2. The
// owner approved gate 2's selective-recovery design for opt-in,
// test-only development only -- no production activation and no real
// workflow cancellation (factory#100's own
// gate-design-selective-6f4fdca and its approval comment) -- and this
// file stays within exactly that: it talks to the pinned DBOS API
// directly, with its own synthetic workflows and an isolated sqlite
// file, never through Engine or core.Store, and wires nothing into
// Engine. The question is what the library itself guarantees across a
// process restart, not this package's own adapter behavior (already
// covered by prelaunch_test.go and engine_test.go).

const (
	replayTopic        = "replay-signal"
	replayRecvTimeout  = 100 * 365 * 24 * time.Hour
	replayAppName      = "replay-characterization"
	replayPollInterval = 5 * time.Millisecond
	replayPollDeadline = 2 * time.Second
)

// replayProbe counts, per workflow ID and independently of DBOS's own
// status rows, how many times a registered workflow function's body has
// actually run from the top. A fresh execution of this function -- never
// a resumed in-process goroutine, since every run here blocks on Recv
// until explicitly signalled -- is the only way markReached is called
// again for the same ID, which is what tells a real replay apart from
// DBOS merely holding a status row steady.
type replayProbe struct {
	reached sync.Map // map[string]*atomic.Int32
}

func newReplayProbe() *replayProbe { return &replayProbe{} }

func (p *replayProbe) markReached(id string) {
	v, _ := p.reached.LoadOrStore(id, new(atomic.Int32))
	v.(*atomic.Int32).Add(1)
}

func (p *replayProbe) reachedCount(id string) int32 {
	v, ok := p.reached.Load(id)
	if !ok {
		return 0
	}
	return v.(*atomic.Int32).Load()
}

type replayInput struct{ ID string }
type replayResult struct{ Done bool }

// waitForSignal is the one workflow function every synthetic workflow in
// this file registers: mark reached, then durably block on replayTopic --
// the same shape as internal/engine's own runAttempt blocking on
// approvalTopic once a run reaches its approval gate (workflow.go).
// Registering this bound method on two different *replayProbe-independent
// Contexts (simulating two processes) still registers one shared,
// replayable workflow name: "Method values bound to different receivers
// share an FQN" (dbos-transact-golang's own RegisterWorkflow doc, workflow.go).
func (p *replayProbe) waitForSignal(ctx tdbos.Context, in replayInput) (replayResult, error) {
	p.markReached(in.ID)
	if _, err := tdbos.Recv[string](ctx, replayTopic, replayRecvTimeout); err != nil {
		return replayResult{}, err
	}
	return replayResult{Done: true}, nil
}

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// openReplaySQLiteDB opens dbPath with the same DSN pragmas
// internal/engine's own openSQLiteSystemDB (sqlitedb.go) applies for a
// caller-supplied Config.SQLiteSystemDB handle, so this isolated test
// database behaves the same way under concurrent access from two
// simulated processes.
func openReplaySQLiteDB(t *testing.T, dbPath string) *sql.DB {
	t.Helper()
	dsn := dbPath + "?_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("open %s: %v", dbPath, err)
	}
	t.Cleanup(func() { _ = db.Close() })

	const maxAttempts = 20
	var execErr error
	for i := 0; i < maxAttempts; i++ {
		if _, execErr = db.Exec("PRAGMA journal_mode = WAL"); execErr == nil {
			return db
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("set journal_mode=WAL on %s: %v", dbPath, execErr)
	return nil
}

// openReplayContext opens a fresh, unlaunched DBOS context over dbPath and
// registers probe's one workflow function on it, standing in for one
// simulated process's own NewContext+RegisterWorkflow call.
func openReplayContext(t *testing.T, dbPath string, probe *replayProbe) tdbos.Context {
	t.Helper()
	db := openReplaySQLiteDB(t, dbPath)
	dctx, err := tdbos.NewContext(context.Background(), tdbos.Config{
		AppName:        replayAppName,
		SQLiteSystemDB: db,
		Logger:         quietLogger(),
	})
	if err != nil {
		t.Fatalf("dbos.NewContext: %v", err)
	}
	t.Cleanup(func() { _ = tdbos.Shutdown(dctx, 2*time.Second) })
	tdbos.RegisterWorkflow(dctx, probe.waitForSignal)
	return dctx
}

// openReplayClient opens a Client over dbPath the same way
// internal/engine's own newClient does (engine.go): a dedicated *sql.DB,
// never an already-Launched Context's own handle -- the thing that lets
// this test call NewClient and CancelWorkflow before any Context in the
// scenario has ever been launched.
func openReplayClient(t *testing.T, dbPath string) tdbos.Client {
	t.Helper()
	db := openReplaySQLiteDB(t, dbPath)
	client, err := tdbos.NewClient(context.Background(), tdbos.ClientConfig{
		AppName:        replayAppName,
		SQLiteSystemDB: db,
		Logger:         quietLogger(),
	})
	if err != nil {
		t.Fatalf("dbos.NewClient: %v", err)
	}
	t.Cleanup(func() { _ = tdbos.Shutdown(client, 2*time.Second) })
	return client
}

// retrieveReplayStatus reads id's full durable status row (status,
// queue name, and the rest) through client -- a plain DB read, never
// blocking on anything still in flight.
func retrieveReplayStatus(t *testing.T, client tdbos.Client, id string) tdbos.WorkflowStatus {
	t.Helper()
	handle, err := tdbos.RetrieveWorkflow[replayResult](client, id)
	if err != nil {
		t.Fatalf("RetrieveWorkflow(%s): %v", id, err)
	}
	st, err := handle.GetStatus()
	if err != nil {
		t.Fatalf("GetStatus(%s): %v", id, err)
	}
	return st
}

func replayStatus(t *testing.T, client tdbos.Client, id string) tdbos.WorkflowStatusType {
	t.Helper()
	return retrieveReplayStatus(t, client, id).Status
}

func awaitReachedAtLeast(t *testing.T, probe *replayProbe, id string, want int32) {
	t.Helper()
	deadline := time.Now().Add(replayPollDeadline)
	for {
		if probe.reachedCount(id) >= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("workflow %s reached %d times, want >= %d", id, probe.reachedCount(id), want)
		}
		time.Sleep(replayPollInterval)
	}
}

func awaitWorkflowStatus(t *testing.T, client tdbos.Client, id string, want tdbos.WorkflowStatusType) {
	t.Helper()
	deadline := time.Now().Add(replayPollDeadline)
	for {
		got := replayStatus(t, client, id)
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("workflow %s status = %q, want %q", id, got, want)
		}
		time.Sleep(replayPollInterval)
	}
}

// startAndParkTwoWorkflows launches a first simulated process, starts both
// given workflow IDs, waits for each one's body to have started running
// at least once (markReached, called before the body's own Recv call --
// this proves the function ran, not that its Recv has already durably
// parked), then shuts that process down without ever resolving either.
// dbos.go's own Shutdown doc covers the rest regardless of how far each
// one got: "In-flight workflows observe the cancellation and unwind, but
// are not durably cancelled: their status rows are left PENDING so they
// are recovered on the next launch rather than marked CANCELLED."
func startAndParkTwoWorkflows(t *testing.T, dbPath string, probe *replayProbe, idA, idB string) {
	t.Helper()
	first := openReplayContext(t, dbPath, probe)
	if err := tdbos.Launch(first); err != nil {
		t.Fatalf("Launch (process A): %v", err)
	}
	for _, id := range []string{idA, idB} {
		if _, err := tdbos.RunWorkflow(first, probe.waitForSignal, replayInput{ID: id}, tdbos.WithWorkflowID(id)); err != nil {
			t.Fatalf("RunWorkflow(%s): %v", id, err)
		}
	}
	awaitReachedAtLeast(t, probe, idA, 1)
	awaitReachedAtLeast(t, probe, idB, 1)
	if err := tdbos.Shutdown(first, 2*time.Second); err != nil {
		t.Fatalf("Shutdown (process A): %v", err)
	}
}

// TestCancelBeforeLaunch_PreventsReplay_UnrelatedWorkflowStillCompletes
// answers the question behind onrise-factory/factory#100's gate 2 design
// ("Stop verified survivors before replay"): does calling a Client's
// CancelWorkflow for one PENDING workflow, strictly before the next
// process's Launch ever runs, keep that one workflow from resuming --
// while an unrelated PENDING workflow in the same database replays and
// completes normally?
//
// See TestNoCancelBeforeLaunch_BothWorkflowsReplayNormally for this
// test's negative control: without the CancelWorkflow call, the exact
// same "cancel target" workflow replays just like the unrelated one, so
// the "no replay" result below is not an artifact of how these two
// workflows happen to be started or signalled.
func TestCancelBeforeLaunch_PreventsReplay_UnrelatedWorkflowStillCompletes(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(root, "replay.db")
	probe := newReplayProbe()

	const cancelTargetID = "cancel-target"
	const unrelatedID = "unrelated"

	startAndParkTwoWorkflows(t, dbPath, probe, cancelTargetID, unrelatedID)

	client := openReplayClient(t, dbPath)
	if got := replayStatus(t, client, cancelTargetID); got != tdbos.WorkflowStatusPending {
		t.Fatalf("cancel target status before cancel = %q, want PENDING", got)
	}
	if got := replayStatus(t, client, unrelatedID); got != tdbos.WorkflowStatusPending {
		t.Fatalf("unrelated status before Launch = %q, want PENDING", got)
	}

	// NewClient, then CancelWorkflow -- both strictly before process B's
	// Launch runs below.
	if err := tdbos.CancelWorkflow(client, cancelTargetID); err != nil {
		t.Fatalf("CancelWorkflow: %v", err)
	}
	if got := replayStatus(t, client, cancelTargetID); got != tdbos.WorkflowStatusCancelled {
		t.Fatalf("cancel target status after cancel = %q, want CANCELLED", got)
	}

	// Process B ("restart"): a fresh Context over the same file, launched
	// only after the cancellation above.
	second := openReplayContext(t, dbPath, probe)
	if err := tdbos.Launch(second); err != nil {
		t.Fatalf("Launch (process B): %v", err)
	}

	// Reliable, bounded, observable recovery boundary -- no polling, no
	// sleep: Launch's own recovery pass (dbos.go's Launch) runs
	// recoverPendingWorkflows synchronously and returns before Launch
	// ever starts the queue runner goroutine that would later dispatch
	// anything ("go func() { c.queueRunner.run(c) }()" comes after it in
	// dbos.go). That pass is itself one synchronous
	// UPDATE workflow_status SET status = ENQUEUED ... WHERE status =
	// PENDING (system_database.go's ReenqueueForRecovery), which sets
	// queue_name on every row it moves off bare PENDING. By the instant
	// Launch returns, that write has already either moved a workflow off
	// PENDING or left it untouched -- there is no later goroutine still
	// deciding *that*. But the queue runner goroutine Launch starts right
	// after is not synchronized with Launch's own return in any way: it
	// runs concurrently with the rest of Launch's remaining work (auto-
	// upgrade, background jobs, the scheduler) and may already have
	// dequeued and claimed the row -- ENQUEUED -> PENDING, via its own
	// claim UPDATE ... WHERE status = ENQUEUED (system_database.go's
	// dequeueWorkflows) -- before this check runs. That claim never
	// touches queue_name, so asserting queue_name is set and status is
	// one of the two states consistent with recovery (still-ENQUEUED, or
	// already-claimed-PENDING) is a fact about this boundary; asserting
	// the exact status is not -- it legitimately races with the queue
	// runner (confirmed under GOMAXPROCS=1: the analogous check in
	// TestNoCancelBeforeLaunch_BothWorkflowsReplayNormally below flaked
	// on exactly this before this fix).
	if st := retrieveReplayStatus(t, client, cancelTargetID); st.Status != tdbos.WorkflowStatusCancelled {
		t.Fatalf("cancel target status immediately after Launch = %+v, want unchanged CANCELLED", st)
	}
	if st := retrieveReplayStatus(t, client, unrelatedID); st.QueueName == "" ||
		(st.Status != tdbos.WorkflowStatusEnqueued && st.Status != tdbos.WorkflowStatusPending) {
		t.Fatalf("unrelated status immediately after Launch = %+v, want ENQUEUED or already-claimed PENDING with a queue name", st)
	}

	// The unrelated workflow's body actually running again, and
	// completing, is necessarily asynchronous (the queue runner launched
	// above still has to dispatch it) -- unlike the synchronous check
	// above, this legitimately needs to wait for an event, not a fixed
	// sleep.
	awaitReachedAtLeast(t, probe, unrelatedID, 2)
	if err := tdbos.Send(client, unrelatedID, "go", replayTopic); err != nil {
		t.Fatalf("Send(unrelated): %v", err)
	}
	awaitWorkflowStatus(t, client, unrelatedID, tdbos.WorkflowStatusSuccess)

	// A second, independent boundary, now that the unrelated workflow is
	// done: shut process B down and require it to actually finish.
	// Shutdown's own contract (dbos.go) is to wait for the queue runner
	// to stop polling and for every in-flight workflow to unwind before
	// it returns with no error. That is the bounded join the
	// suppression check below needs -- not "the unrelated workflow
	// finished, so there was probably enough time for everything else
	// too" -- because once Shutdown returns cleanly, no live goroutine
	// in process B can still, belatedly, dispatch the cancelled
	// workflow. A delayed replay racing the unrelated one would still
	// be caught here: Shutdown would have to wait for it first (and
	// reachedCount would already read 2), it would not slip past
	// unnoticed.
	if err := tdbos.Shutdown(second, 2*time.Second); err != nil {
		t.Fatalf("Shutdown (process B): %v", err)
	}
	if got := probe.reachedCount(cancelTargetID); got != 1 {
		t.Fatalf("cancel target reached %d times after process B's queue runner fully stopped, want unchanged 1 (no replay)", got)
	}
	if st := retrieveReplayStatus(t, client, cancelTargetID); st.Status != tdbos.WorkflowStatusCancelled {
		t.Fatalf("cancel target status after process B shut down = %+v, want unchanged CANCELLED", st)
	}

	// Explicit resume, in a fresh process C -- not process B, which is
	// now fully shut down above and could not dispatch anything even if
	// it wanted to. ResumeWorkflow (workflow.go's own doc) needs no
	// Launch: it is a Client call, a plain DB write, exactly like
	// CancelWorkflow earlier. Calling it here moves cancel target off
	// CANCELLED before process C's Launch ever runs, so C's own recovery
	// pass -- scoped to status = PENDING, same as process B's above --
	// provably does not touch it either: whatever runs it next can only
	// be the explicit resume's own re-enqueue, dispatched by process C's
	// queue runner, never a delayed leftover from B or an automatic
	// replay by C.
	if _, err := tdbos.ResumeWorkflow[replayResult](client, cancelTargetID); err != nil {
		t.Fatalf("ResumeWorkflow: %v", err)
	}
	if st := retrieveReplayStatus(t, client, cancelTargetID); st.Status == tdbos.WorkflowStatusCancelled {
		t.Fatalf("cancel target status after ResumeWorkflow = %+v, want no longer CANCELLED", st)
	}

	third := openReplayContext(t, dbPath, probe)
	if err := tdbos.Launch(third); err != nil {
		t.Fatalf("Launch (process C): %v", err)
	}
	awaitReachedAtLeast(t, probe, cancelTargetID, 2)
	if err := tdbos.Send(client, cancelTargetID, "go", replayTopic); err != nil {
		t.Fatalf("Send(cancel target after resume): %v", err)
	}
	awaitWorkflowStatus(t, client, cancelTargetID, tdbos.WorkflowStatusSuccess)
}

// TestNoCancelBeforeLaunch_BothWorkflowsReplayNormally is the negative
// control TestCancelBeforeLaunch_PreventsReplay_UnrelatedWorkflowStillCompletes
// depends on: the identical two-workflow, shutdown-without-resolving
// scenario, but never calling CancelWorkflow. Both workflows -- including
// the one the other test cancels -- must replay and complete here. If
// this test ever failed, the other test's "no replay" result would prove
// nothing about CancelWorkflow: it could just as well mean these
// synthetic workflows never replay at all, cancelled or not.
func TestNoCancelBeforeLaunch_BothWorkflowsReplayNormally(t *testing.T) {
	root := t.TempDir()
	dbPath := filepath.Join(root, "replay.db")
	probe := newReplayProbe()

	const wouldBeCancelTargetID = "would-be-cancel-target"
	const unrelatedID = "unrelated"

	startAndParkTwoWorkflows(t, dbPath, probe, wouldBeCancelTargetID, unrelatedID)

	client := openReplayClient(t, dbPath)
	second := openReplayContext(t, dbPath, probe)
	if err := tdbos.Launch(second); err != nil {
		t.Fatalf("Launch (process B): %v", err)
	}

	// Same synchronous boundary as the other test, immediately after
	// Launch: both workflows were PENDING, so recoverPendingWorkflows'
	// one synchronous UPDATE (system_database.go's ReenqueueForRecovery)
	// moves both of them off bare PENDING and sets queue_name on both,
	// not just one. Status itself may already have moved past ENQUEUED
	// for either one: the queue runner goroutine Launch starts afterward
	// races independently of Launch's own return and can claim a row
	// (ENQUEUED -> PENDING, dequeueWorkflows' own claim UPDATE, which
	// leaves queue_name alone) before this check runs -- see the longer
	// explanation on the analogous check in
	// TestCancelBeforeLaunch_PreventsReplay_UnrelatedWorkflowStillCompletes
	// above, which this mirrors.
	for _, id := range []string{wouldBeCancelTargetID, unrelatedID} {
		if st := retrieveReplayStatus(t, client, id); st.QueueName == "" ||
			(st.Status != tdbos.WorkflowStatusEnqueued && st.Status != tdbos.WorkflowStatusPending) {
			t.Fatalf("%s status immediately after Launch = %+v, want ENQUEUED or already-claimed PENDING with a queue name", id, st)
		}
	}

	for _, id := range []string{wouldBeCancelTargetID, unrelatedID} {
		awaitReachedAtLeast(t, probe, id, 2)
		if err := tdbos.Send(client, id, "go", replayTopic); err != nil {
			t.Fatalf("Send(%s): %v", id, err)
		}
		awaitWorkflowStatus(t, client, id, tdbos.WorkflowStatusSuccess)
	}
}
