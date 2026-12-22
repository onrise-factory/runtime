//go:build linux || darwin

package engine_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/ownership"
)

// reserveOwnershipEvidence creates attemptID's launch directory and reserves
// (but never launches) a real ownership.Record there: launch evidence that
// proves the helper never crossed authorization, so ownership.Recover's own
// verdict is FencedDecision. It returns the directory and the exact record
// reserved, so a caller that goes on to call ownership.Launch reuses the
// identical helper identity sameLaunch requires rather than minting a
// second, possibly mismatched one.
func reserveOwnershipEvidence(t *testing.T, eng *engine.Engine, attemptID string, generation uint64) (string, ownership.Record) {
	t.Helper()
	dir, err := engine.OwnershipLaunchDirForTest(eng, attemptID)
	if err != nil {
		t.Fatalf("OwnershipLaunchDirForTest: %v", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir launch dir: %v", err)
	}
	record := ownership.Record{Attempt: filepath.Base(dir), Generation: generation, Nonce: "launch-token", HelperPID: os.Getpid(), HelperStart: time.Now().Unix()}
	if err := ownership.Reserve(context.Background(), dir, record); err != nil {
		t.Fatalf("ownership.Reserve: %v", err)
	}
	return dir, record
}

// TestStart_WithManagedGeneration_BindsManagedRow proves the other half of
// Factory #100's activation: an Engine opened with WithManagedGeneration
// (the pipeline's own durable ownership.BindGeneration value) makes Start
// bind a managed row at that generation, instead of the legacy unmanaged
// one -- the engine-side half of wiring the pipeline's durable generation
// through to the verified ownership layer. A managed attempt with no
// admission proof parks fail-closed (the existing, unchanged guarantee),
// so this proves the binding by reading the row directly rather than
// waiting for Start to return.
func TestStart_WithManagedGeneration_BindsManagedRow(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "start-managed-generation")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	generation, err := ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}

	exec := &countedExecutor{}
	eng, err := engine.Open(context.Background(), root, store, exec, engine.WithManagedGeneration(generation))
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	startErr := make(chan error, 1)
	go func() { startErr <- eng.Start(context.Background(), run.ID, attempt, "") }()
	pollUntil(t, core.RunNeedsReconcile, func() core.RunState { return getRun(t, store, run.ID).State })

	managed, generation, err := engine.ManagedAttemptForTest(context.Background(), eng, string(attempt.ID))
	if err != nil {
		t.Fatalf("ManagedAttemptForTest: %v", err)
	}
	if !managed || generation == 0 {
		t.Fatalf("managed=%v generation=%d, want managed=true nonzero generation", managed, generation)
	}
	if n := exec.calls.Load(); n != 0 {
		t.Fatalf("executor calls = %d, want 0 (parked fail-closed, no admission proof given)", n)
	}

	if err := eng.Cancel(context.Background(), run.ID, attempt, getRun(t, store, run.ID).Version); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	select {
	case err := <-startErr:
		_ = err // Cancel's own Store write already decided the run's outcome; this only proves Start's blocked goroutine unblocked.
	case <-time.After(2 * time.Second):
		t.Fatal("Start's blocked goroutine never returned after Cancel")
	}
}

// TestStart_WithOriginatingAttempt_SelfAdmitsFreshBinding proves Factory
// #100's activation the other blocker requires: Pipeline.Run's own engine
// -- opened with both WithManagedGeneration and WithOriginatingAttempt --
// runs its step immediately instead of parking, because this Start call
// itself just bound the brand-new managed row under its own exclusive
// claim. This is the one case TestStart_WithManagedGeneration_BindsManagedRow
// deliberately does not exercise (it never sets WithOriginatingAttempt).
func TestStart_WithOriginatingAttempt_SelfAdmitsFreshBinding(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "start-originating-fresh")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	generation, err := ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}

	exec := &countedExecutor{}
	eng, err := engine.Open(context.Background(), root, store, exec, engine.WithManagedGeneration(generation), engine.WithOriginatingAttempt())
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	if err := eng.Start(context.Background(), run.ID, attempt, ""); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if n := exec.calls.Load(); n != 1 {
		t.Fatalf("executor calls = %d, want 1 (originating attempt self-admitted)", n)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, run.ID).State })
}

// TestStart_WithOriginatingAttempt_NeverAdmitsAnExistingRow proves "no
// blanket self-admission": WithOriginatingAttempt only ever self-admits
// the row its own Start call freshly bound. A second Start for an
// attempt id that already has a managed row -- standing in for a
// recovery or replay scenario -- still fails closed at
// ErrManagedAttemptConflict, and the executor is never invoked.
func TestStart_WithOriginatingAttempt_NeverAdmitsAnExistingRow(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "start-originating-conflict")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	generation, err := ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}

	exec := &countedExecutor{}
	eng, err := engine.Open(context.Background(), root, store, exec, engine.WithManagedGeneration(generation), engine.WithOriginatingAttempt())
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, generation); err != nil {
		t.Fatalf("pre-bind: %v", err)
	}
	if err := eng.Start(context.Background(), run.ID, attempt, ""); !errors.Is(err, engine.ErrManagedAttemptConflict) {
		t.Fatalf("Start error = %v, want ErrManagedAttemptConflict", err)
	}
	if n := exec.calls.Load(); n != 0 {
		t.Fatalf("executor calls = %d, want 0 (pre-existing row must never be self-admitted)", n)
	}
}

// TestRecover_ManagedAttemptNeverLaunched_OwnershipProvesSafeReplay proves
// Recover's own ownership-verified admission: a managed attempt whose
// launch evidence never crossed authorization (Reserved, never Launched)
// is provably safe to replay, so Recover admits it itself and dispatches
// the step -- Factory #100's activation, closing the "separate
// out-of-scope activation branch" AdmitManagedAttempt's doc comment
// describes.
func TestRecover_ManagedAttemptNeverLaunched_OwnershipProvesSafeReplay(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "recover-managed-ownership-fenced")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	generation, err := ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}

	exec := &countedExecutor{}
	eng, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, generation); err != nil {
		t.Fatalf("bind: %v", err)
	}
	reserveOwnershipEvidence(t, eng, string(attempt.ID), generation)

	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, run.ID).State })
	if n := exec.calls.Load(); n != 1 {
		t.Fatalf("executor calls = %d, want 1 (ownership proved safe replay)", n)
	}
}

// TestRecover_ManagedAttemptLaunchedAndRunning_OwnershipKeepsNeedsReconcile
// proves the other half of the same seam: launch evidence that proves the
// helper DID cross authorization (Running) cannot be proven safe to replay
// by Recover alone, so the attempt still parks at needs_reconcile with no
// signal sent and no step dispatched -- unchanged from before activation.
func TestRecover_ManagedAttemptLaunchedAndRunning_OwnershipKeepsNeedsReconcile(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "recover-managed-ownership-running")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	generation, err := ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}

	exec := &countedExecutor{}
	eng, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, generation); err != nil {
		t.Fatalf("bind: %v", err)
	}
	dir, record := reserveOwnershipEvidence(t, eng, string(attempt.ID), generation)
	if err := ownership.Launch(context.Background(), dir, record, func() (int, error) { return 424242, nil }); err != nil {
		t.Fatalf("ownership.Launch: %v", err)
	}

	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if n := exec.calls.Load(); n != 0 {
		t.Fatalf("executor calls = %d, want 0 (live/uncertain ownership must never be replayed)", n)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunNeedsReconcile {
		t.Fatalf("run state = %q, want %q", got, core.RunNeedsReconcile)
	}
}
