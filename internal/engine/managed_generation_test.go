package engine_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

// TestStart_WithManagedGenerationProviderBindsManagedAtomically proves
// Factory #100 Gate 2's production Start wiring: when a generation
// provider is installed, Start persists Managed and the provider's own
// generation atomically with its bookkeeping row, instead of the
// legacy write -- and, since nothing has independently verified this
// attempt's ownership proof yet, the engine's own existing guard parks
// it (needs_reconcile, no signal) rather than running its step
// unproven. Only once this test calls AdmitManagedAttempt, standing in
// for a separate caller's own independent verification, does the
// parked attempt resume and reach its normal terminal state -- proving
// the bind alone never bypasses admission.
func TestStart_WithManagedGenerationProviderBindsManagedAtomically(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := sqlite.Open(ctx, sqlite.WithRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	exec := &countedExecutor{}
	var calls int
	eng, err := engine.Open(ctx, root, store, exec, engine.WithManagedGenerationProvider(func(context.Context, string, core.Attempt) (uint64, error) {
		calls++
		return 99, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	run := createRun(t, store, "managed-bind")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	started := make(chan error, 1)
	go func() { started <- eng.Start(ctx, run.ID, attempt, "") }()
	deadline := time.Now().Add(5 * time.Second)
	for getRun(t, store, run.ID).State != core.RunNeedsReconcile {
		if time.Now().After(deadline) {
			t.Fatal("run did not park awaiting admission")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if calls != 1 {
		t.Fatalf("provider calls = %d, want 1", calls)
	}
	managed, generation, err := engine.ManagedAttemptForTest(ctx, eng, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}
	if !managed || generation != 99 {
		t.Fatalf("managed = %v, generation = %d, want true, 99", managed, generation)
	}
	if exec.calls.Load() != 0 {
		t.Fatal("executor ran before admission, with no verified ownership proof")
	}
	if err := eng.AdmitManagedAttempt(ctx, string(attempt.ID)); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-started:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Start did not return after admission")
	}
	if got := getRun(t, store, run.ID).State; got != core.RunSucceeded {
		t.Fatalf("run state = %q", got)
	}
}

// TestStart_WithManagedGenerationProviderZeroFailsClosedBeforeLaunch
// proves the zero-generation case fails closed (ErrManagedProofRequired)
// strictly before this package's own one-time DBOS Launch ever runs:
// the launch-boundary hook, which fires on entry to ensureLaunched
// before launchOnce ever executes, must never fire for this call.
func TestStart_WithManagedGenerationProviderZeroFailsClosedBeforeLaunch(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := sqlite.Open(ctx, sqlite.WithRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	exec := &countedExecutor{}
	eng, err := engine.Open(ctx, root, store, exec, engine.WithManagedGenerationProvider(func(context.Context, string, core.Attempt) (uint64, error) {
		return 0, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	var launchAttempted bool
	engine.SetLaunchAttemptHookForTest(eng, func() { launchAttempted = true })
	run := createRun(t, store, "managed-bind-zero")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	err = eng.Start(ctx, run.ID, attempt, "")
	if !errors.Is(err, engine.ErrManagedProofRequired) {
		t.Fatalf("Start error = %v, want ErrManagedProofRequired", err)
	}
	if launchAttempted {
		t.Fatal("DBOS Launch was attempted despite the zero-generation refusal")
	}
	if got := exec.calls.Load(); got != 0 {
		t.Fatalf("executor calls = %d, want 0", got)
	}
}
