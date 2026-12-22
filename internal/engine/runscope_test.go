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
