package engine_test

import (
	"context"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
)

// TestRunAttempt_ForeignRunScope_NeverExecutesUnderWrongFactory proves
// WithRunScope's own production step guard (pass 3 review, blocker 2
// continuation: "foreign LEGACY unmanaged pending row bypasses managed
// gate, executes under wrong load.Factory on Launch"). Launch's own
// replay, and this package's own Recover loop, both sweep EVERY attempt
// row sharing one onrise.db, not only rows belonging to the one run an
// Engine instance's own compositeExecutor was actually built from. An
// unmanaged (legacy, pre-Gate-2) row has no admission gate at all to
// stop its real step from running under a different run's own exec/
// factory -- runB's attemptB here is never managed, so only WithRunScope
// itself can ever protect it. runA's own attemptA, matching this
// Engine's own scope, must still run exactly as before: "preserve legacy
// same-run compatibility".
func TestRunAttempt_ForeignRunScope_NeverExecutesUnderWrongFactory(t *testing.T) {
	exec := &countedExecutor{}
	root, store := openRootedStore(t)
	eng, err := engine.Open(context.Background(), root, store, exec, engine.WithRunScope("runA"))
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	runA := createRun(t, store, "runA")
	runB := createRun(t, store, "runB")
	attemptA := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	attemptB := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	if err := eng.Start(context.Background(), runA.ID, attemptA, ""); err != nil {
		t.Fatalf("Start for the engine's own scoped run: %v", err)
	}
	if n := exec.calls.Load(); n != 1 {
		t.Fatalf("executor calls after same-run Start = %d, want 1 (legacy same-run compatibility preserved)", n)
	}

	errCh := make(chan error, 1)
	go func() { errCh <- eng.Start(context.Background(), runB.ID, attemptB, "") }()
	select {
	case err := <-errCh:
		t.Fatalf("Start for a foreign run returned early (err=%v): must park, never finish unguarded", err)
	case <-time.After(300 * time.Millisecond):
	}
	if n := exec.calls.Load(); n != 1 {
		t.Fatalf("executor calls after foreign-run Start = %d, want still 1 (never executed under runA's own scope/factory)", n)
	}
	if got := getRun(t, store, runB.ID).State; got != core.RunRunning {
		t.Fatalf("runB state = %q, want RunRunning (never touched by this call's own Store writes)", got)
	}
}

// TestRunAttempt_ForeignRunScope_EnforcedAgainAfterCheckpointedStepReplay
// proves pass 4 review's finding 1: the embedded scope check above only
// ever runs inside RunAsStep's own closure, which DBOS replays (a fresh
// Launch here, over the same root, simulating a restart) skip entirely
// once the step is durably checkpointed successful -- so a row that was
// NOT foreign while its own step actually ran (attemptA started under
// this same, unscoped first engine) can still reach runAttempt's own
// post-step effects unguarded on a later replay, in a process now
// scoped to a different run entirely. This attempt is deliberately
// unmanaged (legacy): only the runScope guard, never an admission gate,
// can ever protect it here, and Send (a generic API, not itself scoped)
// still lets a caller holding this foreign-scoped engine deliver
// attemptA's own real decision -- proving whether the replay actually
// reached Recv (bug: the run finishes, under the wrong engine) or
// parked before ever reaching it (fixed: the decision is durably
// recorded but never consumed, and the run stays exactly as it was).
func TestRunAttempt_ForeignRunScope_EnforcedAgainAfterCheckpointedStepReplay(t *testing.T) {
	exec1 := &countedExecutor{}
	root, store := openRootedStore(t)
	runA := createRun(t, store, "scope-replay-runA")
	runB := createRun(t, store, "scope-replay-runB")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	first, err := engine.Open(context.Background(), root, store, exec1, engine.WithRunScope(runA.ID))
	if err != nil {
		t.Fatalf("engine.Open (first): %v", err)
	}
	if err := first.Start(context.Background(), runA.ID, attempt, "g1"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if n := exec1.calls.Load(); n != 1 {
		t.Fatalf("executor calls after Start = %d, want 1 (the step's own real, checkpointed execution)", n)
	}
	if got := getRun(t, store, runA.ID).State; got != core.RunWaitingApproval {
		t.Fatalf("run state after Start = %q, want %q", got, core.RunWaitingApproval)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close (first): %v", err)
	}

	exec2 := &countedExecutor{}
	second, err := engine.Open(context.Background(), root, store, exec2, engine.WithRunScope(runB.ID))
	if err != nil {
		t.Fatalf("engine.Open (second): %v", err)
	}
	t.Cleanup(func() { _ = second.Close() })
	if err := second.Recover(context.Background()); err != nil {
		t.Fatalf("Recover (second): %v", err)
	}
	time.Sleep(200 * time.Millisecond) // let the async replay fully settle

	if n := exec2.calls.Load(); n != 0 {
		t.Fatalf("executor calls after foreign-scope replay = %d, want 0 (checkpointed step must never re-run)", n)
	}

	// A generic Send, naming attemptA's own real run/gate, delivered
	// through this foreign-scoped engine handle: only a workflow
	// actually sitting at Recv ever consumes it.
	if err := second.Send(context.Background(), runA.ID, "g1", string(attempt.ID), "alice", true); err != nil {
		t.Fatalf("Send: %v", err)
	}
	// Measured against the bug (reverted locally while writing this
	// test): an unguarded replay reaches Recv and finishes the run
	// within about 1s of Send. 5s, polled, comfortably covers that
	// without ever waiting the full bound on the fixed path.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got := getRun(t, store, runA.ID).State; got != core.RunWaitingApproval {
			t.Fatalf("run state after Send through a foreign-scoped replay = %q, want unchanged %q (finished under the wrong engine's own scope)", got, core.RunWaitingApproval)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
