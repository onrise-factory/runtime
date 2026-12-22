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

type stagedExecutor struct {
	countedExecutor
	steps []string
}

func (e *stagedExecutor) ManagedLaunchSteps() []string { return e.steps }

type blockingManagedExecutor struct {
	entered chan struct{}
	release chan struct{}
}

func (e *blockingManagedExecutor) Run(ctx context.Context, _ core.StepInput) (core.StepResult, error) {
	close(e.entered)
	select {
	case <-e.release:
		return core.StepResult{Status: core.StepSucceeded}, nil
	case <-ctx.Done():
		return core.StepResult{}, ctx.Err()
	}
}

func reserveStep(t *testing.T, root, attemptID, step string, generation uint64) {
	t.Helper()
	dir, err := ownership.LaunchDir(root, attemptID, step)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	record := ownership.Record{Attempt: filepath.Base(dir), Generation: generation, Nonce: "stage-token", HelperPID: os.Getpid(), HelperStart: time.Now().Unix()}
	if err := ownership.Reserve(context.Background(), dir, record); err != nil {
		t.Fatal(err)
	}
}

func TestRecoverRejectsForeignLaunchEvidence(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "foreign-launch")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	generation, err := ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}
	exec := &countedExecutor{}
	eng, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, generation); err != nil {
		t.Fatal(err)
	}
	reserveOwnershipEvidence(t, eng, string(attempt.ID), generation)
	dir, err := ownership.LaunchDir(root, string(attempt.ID), "0/run_agent")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	record := ownership.Record{Attempt: filepath.Base(dir), Generation: generation, Nonce: "stage-token", HelperPID: os.Getpid(), HelperStart: time.Now().Unix()}
	if err := ownership.Reserve(context.Background(), dir, record); err != nil {
		t.Fatal(err)
	}
	if err := ownership.Launch(context.Background(), dir, record, func() (int, error) { return 424242, nil }); err != nil {
		t.Fatal(err)
	}
	if err := eng.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunNeedsReconcile {
		t.Fatalf("state = %s, want needs_reconcile", got)
	}
	if got := exec.calls.Load(); got != 0 {
		t.Fatalf("executor calls = %d, want 0", got)
	}
}

func TestRecoverDoesNotReviveCancelledIntent(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "cancelled-intent")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	exec := &countedExecutor{}
	eng, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	if err := engine.RecordIntentOnlyAttemptForTest(eng, run.ID, attempt); err != nil {
		t.Fatal(err)
	}
	if err := store.WithTx(context.Background(), func(tx core.StoreTx) error {
		return tx.UpdateRunState(context.Background(), run.ID, run.Version, core.RunCancelled)
	}); err != nil {
		t.Fatal(err)
	}
	if err := eng.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunCancelled {
		t.Fatalf("state = %s, want cancelled", got)
	}
	if got := exec.calls.Load(); got != 0 {
		t.Fatalf("executor calls = %d, want 0", got)
	}
}

func TestStartRejectsGenerationWithoutDurableBinding(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "foreign-generation")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	exec := &countedExecutor{}
	eng, err := engine.Open(context.Background(), root, store, exec, engine.WithManagedGeneration(7))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	if err := eng.Start(context.Background(), run.ID, attempt, ""); !errors.Is(err, engine.ErrManagedAttemptGenerationMismatch) {
		t.Fatalf("Start error = %v", err)
	}
	if got := exec.calls.Load(); got != 0 {
		t.Fatalf("executor calls = %d", got)
	}
}

func TestManualAdmissionRejectsUnprovenAttempt(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "manual-unproven")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	eng, err := engine.Open(context.Background(), root, store, &countedExecutor{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, 7); err != nil {
		t.Fatal(err)
	}
	if err := eng.AdmitManagedAttempt(context.Background(), string(attempt.ID), 7); !errors.Is(err, engine.ErrManagedAttemptUnproven) {
		t.Fatalf("admission error = %v", err)
	}
}

func TestRecoverAcceptsFencedFirstStageWithKnownManifest(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "known-stage")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	generation, err := ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}
	exec := &stagedExecutor{steps: []string{"0/run_agent", "1/run_agent"}}
	eng, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, generation); err != nil {
		t.Fatal(err)
	}
	reserveStep(t, root, string(attempt.ID), "0/run_agent", generation)
	if err := eng.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, run.ID).State })
	if got := exec.calls.Load(); got != 1 {
		t.Fatalf("executor calls = %d, want 1", got)
	}
}

func TestRecoverClaimExcludesSecondEngineAndReleasesOnRestart(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "exclusive-claim")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	generation, err := ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}
	blocking := &blockingManagedExecutor{entered: make(chan struct{}), release: make(chan struct{})}
	first, err := engine.Open(context.Background(), root, store, blocking)
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.BindManagedAttemptForTest(context.Background(), first, run.ID, attempt, generation); err != nil {
		t.Fatal(err)
	}
	reserveOwnershipEvidence(t, first, string(attempt.ID), generation)
	secondExec := &countedExecutor{}
	second, err := engine.Open(context.Background(), root, store, secondExec)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Close() }()
	if err := first.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-blocking.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first executor did not start")
	}
	if err := second.Recover(context.Background()); err == nil {
		t.Fatal("second engine admitted claimed attempt")
	}
	if got := secondExec.calls.Load(); got != 0 {
		t.Fatalf("second executor calls = %d", got)
	}
	close(blocking.release)
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, run.ID).State })
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := engine.Open(context.Background(), root, store, secondExec)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = restarted.Close() }()
	if err := restarted.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := secondExec.calls.Load(); got != 0 {
		t.Fatalf("restart replayed terminal attempt: %d", got)
	}
}
