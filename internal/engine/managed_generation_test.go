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

// TestStart_FreshBindAdmitsImmediatelyAndNeverParks proves the fix for
// a real deadlock this suite caught directly: binding Managed without
// ever admitting it leaves the step closure parked in awaitAdmission
// forever, and Start itself then blocks forever on its own wait
// channel, since nothing sends a signal for a workflow that never
// reaches a decision point. A provider that reports fresh=true is
// Start's own positive proof that this attempt was just reserved, not
// resumed -- so Start admits it synchronously, before ensureRunning,
// ensureLaunched or RunWorkflow ever run, and the call below must
// return (bounded by the test's own timeout, so a regression fails
// fast instead of hanging the suite) with the run already terminal,
// never touching RunNeedsReconcile.
func TestStart_FreshBindAdmitsImmediatelyAndNeverParks(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := sqlite.Open(ctx, sqlite.WithRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	exec := &countedExecutor{}
	var calls int
	eng, err := engine.Open(ctx, root, store, exec, engine.WithManagedGenerationProvider(func(context.Context, string, core.Attempt) (uint64, bool, error) {
		calls++
		return 99, true, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	run := createRun(t, store, "managed-bind-fresh")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	started := make(chan error, 1)
	go func() { started <- eng.Start(ctx, run.ID, attempt, "") }()
	select {
	case err := <-started:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Start did not return: fresh bind failed to admit before dispatch, reproducing the parking deadlock")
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
	if got := getRun(t, store, run.ID).State; got != core.RunSucceeded {
		t.Fatalf("run state = %q, want RunSucceeded (never parked)", got)
	}
}

// TestStart_NonFreshBindParksRatherThanBlindlyAdmitting proves the
// defensive flip side: a provider reporting fresh=false (its reserved
// generation was already on disk, so this bind must not be trusted as
// a brand-new, never-authorized attempt) leaves Start's bind unadmitted.
// The existing per-step guard then parks the attempt (needs_reconcile,
// no signal) exactly as it already does for any other managed,
// unadmitted attempt -- proving this wiring never substitutes a
// provider's missing proof for a real admission decision.
func TestStart_NonFreshBindParksRatherThanBlindlyAdmitting(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := sqlite.Open(ctx, sqlite.WithRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	exec := &countedExecutor{}
	eng, err := engine.Open(ctx, root, store, exec, engine.WithManagedGenerationProvider(func(context.Context, string, core.Attempt) (uint64, bool, error) {
		return 99, false, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	run := createRun(t, store, "managed-bind-nonfresh")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	go func() { _ = eng.Start(ctx, run.ID, attempt, "") }()
	deadline := time.Now().Add(5 * time.Second)
	for getRun(t, store, run.ID).State != core.RunNeedsReconcile {
		if time.Now().After(deadline) {
			t.Fatal("run did not park awaiting admission")
		}
		time.Sleep(5 * time.Millisecond)
	}
	admitted, err := engine.AttemptAdmittedForTest(eng, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}
	if admitted {
		t.Fatal("a non-fresh bind was admitted without independent verification")
	}
	if exec.calls.Load() != 0 {
		t.Fatal("executor ran before any admission")
	}
	if err := eng.AdmitManagedAttempt(ctx, string(attempt.ID)); err != nil {
		t.Fatal(err)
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
	eng, err := engine.Open(ctx, root, store, exec, engine.WithManagedGenerationProvider(func(context.Context, string, core.Attempt) (uint64, bool, error) {
		return 0, true, nil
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
