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
// own replay contract, done ahead of onrise-factory/factory#100's "block
// unsafe replay" gate (gate 2 there is still pending; nothing here wires
// a check into Engine). It talks to the pinned DBOS API directly, with its
// own synthetic workflows and an isolated sqlite file, never through
// Engine or core.Store: the question is what the library itself guarantees
// across a process restart, not this package's own adapter behavior
// (already covered by prelaunch_test.go and engine_test.go).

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

func replayStatus(t *testing.T, client tdbos.Client, id string) tdbos.WorkflowStatusType {
	t.Helper()
	handle, err := tdbos.RetrieveWorkflow[replayResult](client, id)
	if err != nil {
		t.Fatalf("RetrieveWorkflow(%s): %v", id, err)
	}
	st, err := handle.GetStatus()
	if err != nil {
		t.Fatalf("GetStatus(%s): %v", id, err)
	}
	return st.Status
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
// given workflow IDs, waits for each to durably reach its Recv wait, then
// shuts that process down without ever resolving either -- dbos.go's own
// Shutdown doc: "In-flight workflows observe the cancellation and unwind,
// but are not durably cancelled: their status rows are left PENDING so
// they are recovered on the next launch rather than marked CANCELLED."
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

	// The unrelated workflow replays (its body runs again from the top)
	// and completes once signalled.
	awaitReachedAtLeast(t, probe, unrelatedID, 2)
	if err := tdbos.Send(client, unrelatedID, "go", replayTopic); err != nil {
		t.Fatalf("Send(unrelated): %v", err)
	}
	awaitWorkflowStatus(t, client, unrelatedID, tdbos.WorkflowStatusSuccess)

	// By the time the unrelated workflow has fully completed, Launch's
	// recovery pass and its queue runner have had every opportunity to
	// also replay the cancelled one. It never did: still CANCELLED, body
	// never ran a second time.
	if got := probe.reachedCount(cancelTargetID); got != 1 {
		t.Fatalf("cancel target reached %d times after restart, want unchanged 1 (no replay)", got)
	}
	if got := replayStatus(t, client, cancelTargetID); got != tdbos.WorkflowStatusCancelled {
		t.Fatalf("cancel target status after restart = %q, want unchanged CANCELLED", got)
	}

	// Explicit resume: ResumeWorkflow is the documented way back from
	// CANCELLED (workflow.go's own doc on ResumeWorkflow), re-enqueueing
	// the workflow for the already-launched process B to actually run.
	// CancelWorkflow's own block on automatic replay is reversible, not a
	// dead end -- relevant to gate 2's "make reconciliation explicit".
	if _, err := tdbos.ResumeWorkflow[replayResult](client, cancelTargetID); err != nil {
		t.Fatalf("ResumeWorkflow: %v", err)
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

	for _, id := range []string{wouldBeCancelTargetID, unrelatedID} {
		awaitReachedAtLeast(t, probe, id, 2)
		if err := tdbos.Send(client, id, "go", replayTopic); err != nil {
			t.Fatalf("Send(%s): %v", id, err)
		}
		awaitWorkflowStatus(t, client, id, tdbos.WorkflowStatusSuccess)
	}
}
