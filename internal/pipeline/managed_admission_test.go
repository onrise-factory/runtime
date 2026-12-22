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
