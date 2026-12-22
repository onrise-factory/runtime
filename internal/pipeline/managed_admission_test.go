package pipeline

import (
	"context"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/procs"
)

type noopExecutor struct{}

func (noopExecutor) Run(context.Context, core.StepInput) (core.StepResult, error) {
	return core.StepResult{Status: core.StepSucceeded}, nil
}

// parkManagedAttemptForTest starts attemptID exactly as a real restart
// would find it: its generation was reserved before this call (a prior
// process's own real work, modeled here with a direct write so the
// test controls the value), so Start's own real provider -- the same
// ownership.ReserveGeneration a genuine restart would call -- reports
// fresh=false, binds Managed without ever admitting it, and the step
// closure's existing guard parks the run at needs_reconcile. Returns
// once that state is durably observable.
func parkManagedAttemptForTest(t *testing.T, home string, store core.Store, runID, attemptID string, generation uint64) *engine.Engine {
	t.Helper()
	if err := os.MkdirAll(ownership.AttemptDir(home, attemptID), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ownership.GenerationFile(home, attemptID), []byte(strconv.FormatUint(generation, 10)), 0o600); err != nil { //nolint:gosec // test-only fixed path
		t.Fatal(err)
	}
	ctx := context.Background()
	eng, err := engine.Open(ctx, home, store, noopExecutor{}, engine.WithManagedGenerationProvider(
		func(_ context.Context, _ string, attempt core.Attempt) (uint64, bool, error) {
			return ownership.ReserveGeneration(home, string(attempt.ID))
		},
	))
	if err != nil {
		t.Fatal(err)
	}
	attempt := core.Attempt{ID: core.AttemptID(attemptID), StartedAt: time.Now().UTC()}
	go func() { _ = eng.Start(ctx, runID, attempt, "") }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var run core.Run
		if err := store.WithTx(ctx, func(tx core.StoreTx) error {
			var err error
			run, err = tx.GetRun(ctx, runID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if run.State == core.RunNeedsReconcile {
			return eng
		}
		if time.Now().After(deadline) {
			t.Fatal("attempt did not park at needs_reconcile")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestReconcileManagedAdmission_VerifiedSafeAdmitsAndUnparks proves
// Factory #100 Gate 2's recovery-path proof, driven by the real
// pipeline ownership verification this package already uses for its
// legacy sweep (verifyCurrentAttemptOwnership, procs.RecoverManagedAttempt)
// -- not a stub: a dead helper with no live survivor is independently
// ReplaySafe, so ReconcileManagedAdmission admits attempt1 on the real
// engine at its own bound generation, and the already-parked Start
// call (standing in for DBOS's own replay after a real restart)
// unblocks and reaches a terminal state.
func TestReconcileManagedAdmission_VerifiedSafeAdmitsAndUnparks(t *testing.T) {
	p, home, _ := recoveryFixture(t, core.RunRunning)
	const attemptID = "attempt1"
	eng := parkManagedAttemptForTest(t, home, p.options.Store, "run1", attemptID, 1)
	t.Cleanup(func() { _ = eng.Close() })
	beginRunningOwnership(t, home, attemptID, deadProcess(t), deadProcess(t))

	if err := p.ReconcileManagedAdmission(context.Background(), eng, attemptID, testManagedStepID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for getRecoveryRun(t, p).State == core.RunNeedsReconcile {
		if time.Now().After(deadline) {
			t.Fatal("admitted attempt never resumed past needs_reconcile")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := getRecoveryRun(t, p).State; got != core.RunSucceeded {
		t.Fatalf("run state = %q, want RunSucceeded", got)
	}
}

// TestReconcileManagedAdmission_LiveSurvivorLeavesUnadmitted proves the
// fail-closed half: attempt1's own dedicated launch parent (helper) is
// still alive, so it may still be mid-cleanup on its own --
// verifyCurrentAttemptOwnership must report forced=true without
// touching it, never provably safe while that is true, so
// ReconcileManagedAdmission must never call AdmitManagedAttempt -- the
// attempt stays parked, needs_reconcile, no signal, exactly as if this
// call had never run, and the live helper (never a survivor to stop:
// it is attempt1's own launch parent) is left running untouched.
func TestReconcileManagedAdmission_LiveSurvivorLeavesUnadmitted(t *testing.T) {
	p, home, _ := recoveryFixture(t, core.RunRunning)
	const attemptID = "attempt1"
	eng := parkManagedAttemptForTest(t, home, p.options.Store, "run1", attemptID, 1)
	t.Cleanup(func() { _ = eng.Close() })
	helper, survivor := liveProcess(t), liveProcess(t)
	beginRunningOwnership(t, home, attemptID, helper, survivor)

	if err := p.ReconcileManagedAdmission(context.Background(), eng, attemptID, testManagedStepID); err != nil {
		t.Fatal(err)
	}
	if !procs.IsAlive(helper.PID) {
		t.Fatal("live helper was signalled")
	}
	if !procs.IsAlive(survivor.PID) {
		t.Fatal("recorded process was signalled while its helper is still alive")
	}
	// A short grace period, not just one immediate check: if admission
	// had wrongly happened, the parked goroutine's 20ms poll would move
	// the run out of RunNeedsReconcile well within this window.
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		if got := getRecoveryRun(t, p).State; got != core.RunNeedsReconcile {
			t.Fatalf("run state = %q, want RunNeedsReconcile (still parked)", got)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestRecover_AutomaticallyAdmitsParkedAttemptOnRealRestart proves
// Factory #100's Definition of Done directly: a real pipeline restart,
// driven by Pipeline.Recover alone -- no test code ever calls
// ReconcileManagedAdmission or AdmitManagedAttempt itself -- admits a
// managed attempt that parked awaiting admission before the restart,
// once its own independent ownership verification (a dead helper, no
// live survivor) proves it replay-safe, and lets the parked step
// actually complete.
func TestRecover_AutomaticallyAdmitsParkedAttemptOnRealRestart(t *testing.T) {
	const attemptID = "attempt1"
	p, home, _ := recoveryFixture(t, core.RunRunning, attemptID)
	first := parkManagedAttemptForTest(t, home, p.options.Store, "run1", attemptID, 1)
	beginRunningOwnership(t, home, attemptID, deadProcess(t), deadProcess(t))
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for getRecoveryRun(t, p).State == core.RunNeedsReconcile {
		if time.Now().After(deadline) {
			t.Fatal("parked attempt never resumed via automatic Pipeline.Recover admission")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := getRecoveryRun(t, p).State; got != core.RunSucceeded {
		t.Fatalf("run state = %q, want RunSucceeded", got)
	}
}

// TestRecover_UnverifiedParkedAttemptStaysReconcileOnRealRestart proves
// the fail-closed half of the same automatic wiring: a live helper
// (attempt1's own dedicated launch parent, so it may still be
// mid-cleanup on its own) means Pipeline.Recover's own automatic check
// never admits, and the restart leaves the run exactly where it was.
func TestRecover_UnverifiedParkedAttemptStaysReconcileOnRealRestart(t *testing.T) {
	const attemptID = "attempt1"
	p, home, _ := recoveryFixture(t, core.RunRunning, attemptID)
	first := parkManagedAttemptForTest(t, home, p.options.Store, "run1", attemptID, 1)
	helper, survivor := liveProcess(t), liveProcess(t)
	beginRunningOwnership(t, home, attemptID, helper, survivor)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if !procs.IsAlive(helper.PID) || !procs.IsAlive(survivor.PID) {
		t.Fatal("a live helper's own process tree must never be signalled by recovery")
	}
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		if got := getRecoveryRun(t, p).State; got != core.RunNeedsReconcile {
			t.Fatalf("run state = %q, want RunNeedsReconcile (still parked)", got)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
