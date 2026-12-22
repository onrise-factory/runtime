//go:build linux || darwin

package engine_test

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/ownership"
)

// multiStepExecutor declares more than one managed launch step.
type multiStepExecutor struct {
	steps []string
	calls atomic.Int32
}

func (e *multiStepExecutor) Run(context.Context, core.StepInput) (core.StepResult, error) {
	e.calls.Add(1)
	return core.StepResult{Status: core.StepSucceeded}, nil
}
func (e *multiStepExecutor) ManagedLaunchSteps() []string { return e.steps }

// reserveLaunchAt reserves (never launches) a real ownership.Record at
// attemptID's launch directory for an arbitrary stepID.
func reserveLaunchAt(t *testing.T, root, attemptID, stepID string, generation uint64) (string, ownership.Record) {
	t.Helper()
	dir, err := ownership.LaunchDir(root, attemptID, stepID)
	if err != nil {
		t.Fatalf("LaunchDir: %v", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir launch dir: %v", err)
	}
	record := ownership.Record{Attempt: filepath.Base(dir), Generation: generation, Nonce: stepID + "-token", HelperPID: os.Getpid(), HelperStart: time.Now().Unix()}
	if err := ownership.Reserve(context.Background(), dir, record); err != nil {
		t.Fatalf("ownership.Reserve: %v", err)
	}
	return dir, record
}

func newMultiStageManaged(t *testing.T, name string) (root string, store core.Store, eng *engine.Engine, exec *multiStepExecutor, run core.Run, attempt core.Attempt, generation uint64) {
	t.Helper()
	root, store = openRootedStore(t)
	run = createRun(t, store, name)
	attempt = core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	var err error
	generation, err = ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}
	exec = &multiStepExecutor{steps: []string{"0/run_agent", "1/run_agent"}}
	eng, err = engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, generation); err != nil {
		t.Fatalf("bind: %v", err)
	}
	return
}

// TestRecover_ManagedAttemptMultiStage_AllStagesProvenAdmitsAndReplays
// proves a two-stage attempt with both stages provable is admitted.
func TestRecover_ManagedAttemptMultiStage_AllStagesProvenAdmitsAndReplays(t *testing.T) {
	root, store, eng, exec, run, attempt, generation := newMultiStageManaged(t, "multistage-all-proven")
	reserveLaunchAt(t, root, string(attempt.ID), "0/run_agent", generation)
	reserveLaunchAt(t, root, string(attempt.ID), "1/run_agent", generation)

	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, run.ID).State })
	if n := exec.calls.Load(); n != 1 {
		t.Fatalf("executor calls = %d, want 1 (both stages' own evidence proved safe replay)", n)
	}
}

// TestRecover_ManagedAttemptMultiStage_GapInEarlierStageRejectsAdmission
// proves a gap before the first proven stage fails closed.
func TestRecover_ManagedAttemptMultiStage_GapInEarlierStageRejectsAdmission(t *testing.T) {
	root, store, eng, exec, run, attempt, generation := newMultiStageManaged(t, "multistage-gap")
	reserveLaunchAt(t, root, string(attempt.ID), "1/run_agent", generation)

	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if n := exec.calls.Load(); n != 0 {
		t.Fatalf("executor calls = %d, want 0 (a gap before the first proven stage must never admit)", n)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunNeedsReconcile {
		t.Fatalf("run state = %q, want %q", got, core.RunNeedsReconcile)
	}
}

// TestRecover_ManagedAttemptMultiStage_OneUnprovenStageRejectsAdmission
// proves stage 1's unconfirmable proof blocks the whole attempt.
func TestRecover_ManagedAttemptMultiStage_OneUnprovenStageRejectsAdmission(t *testing.T) {
	root, store, eng, exec, run, attempt, generation := newMultiStageManaged(t, "multistage-one-unproven")
	reserveLaunchAt(t, root, string(attempt.ID), "0/run_agent", generation)
	dir1, record1 := reserveLaunchAt(t, root, string(attempt.ID), "1/run_agent", generation)
	if err := ownership.Launch(context.Background(), dir1, record1, func() (int, error) { return 424242, nil }); err != nil {
		t.Fatalf("ownership.Launch: %v", err)
	}

	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if n := exec.calls.Load(); n != 0 {
		t.Fatalf("executor calls = %d, want 0 (one stage's uncertain evidence must block the whole attempt)", n)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunNeedsReconcile {
		t.Fatalf("run state = %q, want %q", got, core.RunNeedsReconcile)
	}
}

// gatedExecutor implements attemptGate directly.
type gatedExecutor struct {
	admit func(runID, attemptID string) bool
	calls atomic.Int32
}

func (e *gatedExecutor) Run(context.Context, core.StepInput) (core.StepResult, error) {
	e.calls.Add(1)
	return core.StepResult{Status: core.StepSucceeded}, nil
}

func (e *gatedExecutor) AdmitsAttempt(runID, attemptID string) bool { return e.admit(runID, attemptID) }

// TestRecover_ScopedExecutorNeverTouchesAnUnrelatedPendingAttempt proves
// recovering A through an engine admitting only A never advances,
// resets, fences, fails or consumes B's own pending row, and B can
// still be recovered correctly afterward through its own engine.
func TestRecover_ScopedExecutorNeverTouchesAnUnrelatedPendingAttempt(t *testing.T) {
	root, store := openRootedStore(t)

	runA := createRun(t, store, "two-rows-a")
	attemptA := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	genA, err := ownership.BindGeneration(root, string(attemptA.ID))
	if err != nil {
		t.Fatal(err)
	}

	runB := createRun(t, store, "two-rows-b")
	attemptB := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	genB, err := ownership.BindGeneration(root, string(attemptB.ID))
	if err != nil {
		t.Fatal(err)
	}

	execA := &gatedExecutor{admit: func(_, attemptID string) bool { return attemptID == string(attemptA.ID) }}
	engA, err := engine.Open(context.Background(), root, store, execA)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = engA.Close() }()
	if err := engine.BindManagedAttemptForTest(context.Background(), engA, runA.ID, attemptA, genA); err != nil {
		t.Fatal(err)
	}
	reserveOwnershipEvidence(t, engA, string(attemptA.ID), genA)

	// B is set up through its own engine, then closed: engA was never
	// asked about B's attempt and must never touch it.
	engBSetup, err := engine.Open(context.Background(), root, store, &countedExecutor{})
	if err != nil {
		t.Fatal(err)
	}
	if err := engine.BindManagedAttemptForTest(context.Background(), engBSetup, runB.ID, attemptB, genB); err != nil {
		t.Fatal(err)
	}
	reserveOwnershipEvidence(t, engBSetup, string(attemptB.ID), genB)
	if err := engBSetup.Close(); err != nil {
		t.Fatal(err)
	}

	if err := engA.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, runA.ID).State })
	if n := execA.calls.Load(); n != 1 {
		t.Fatalf("execA calls = %d, want 1 (only its own attempt)", n)
	}
	if got := getRun(t, store, runB.ID).State; got == core.RunSucceeded || got == core.RunFailed {
		t.Fatalf("run B state = %q after reopening A alone; B must be left untouched", got)
	}
	if _, err := engine.AttemptWorkflowStatusForTest(engA, string(attemptB.ID)); err == nil {
		t.Fatal("A's engine created a DBOS workflow for B; it must never dispatch an attempt it doesn't admit")
	}

	// B can still be reopened and recovered correctly afterward.
	execB := &countedExecutor{}
	engB, err := engine.Open(context.Background(), root, store, execB)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = engB.Close() }()
	if err := engB.Recover(context.Background()); err != nil {
		t.Fatalf("Recover B: %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, runB.ID).State })
	if n := execB.calls.Load(); n != 1 {
		t.Fatalf("execB calls = %d, want 1", n)
	}
}

// TestRecover_ManagedAttemptMultiStage_StrayLaunchDirectoryRejectsAdmission
// proves a directory naming no expected step is refused as ambiguous.
func TestRecover_ManagedAttemptMultiStage_StrayLaunchDirectoryRejectsAdmission(t *testing.T) {
	root, store, eng, exec, run, attempt, generation := newMultiStageManaged(t, "multistage-stray")
	reserveLaunchAt(t, root, string(attempt.ID), "0/run_agent", generation)
	strayDir := filepath.Join(ownership.AttemptDir(root, string(attempt.ID)), ownership.LaunchesSubdir, "l-stray")
	if err := os.MkdirAll(strayDir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if n := exec.calls.Load(); n != 0 {
		t.Fatalf("executor calls = %d, want 0 (a directory naming no expected step must never admit)", n)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunNeedsReconcile {
		t.Fatalf("run state = %q, want %q", got, core.RunNeedsReconcile)
	}
}

// TestRecover_ScopedExecutorNeverRedeliversOrReconcilesAnUnrelatedAttempt
// proves recovering A through an engine admitting only A never
// delivers B's already-reserved-but-undelivered decision nor
// reconciles C's Store-only crash intent: a Reopen scoped to one
// attempt must never mutate another attempt's side effects, even
// though Recover's single pass walks every row in the shared store.
func TestRecover_ScopedExecutorNeverRedeliversOrReconcilesAnUnrelatedAttempt(t *testing.T) {
	root, store := openRootedStore(t)

	runB := createRun(t, store, "scope-b")
	attemptB := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	engBSetup, err := engine.Open(context.Background(), root, store, &countedExecutor{})
	if err != nil {
		t.Fatal(err)
	}
	startDone := make(chan error, 1)
	go func() { startDone <- engBSetup.Start(context.Background(), runB.ID, attemptB, "g1") }()
	if err := <-startDone; err != nil {
		t.Fatal(err)
	}
	if got := getRun(t, store, runB.ID).State; got != core.RunWaitingApproval {
		t.Fatalf("run B state = %q, want %q", got, core.RunWaitingApproval)
	}
	if _, err := engine.ReserveDecisionForTest(context.Background(), engBSetup, string(attemptB.ID), "alice", true); err != nil {
		t.Fatal(err)
	}
	// engBSetup stays open and holds its executor lock: B is actively
	// served by its own running engine when A reopens, not a dead one.
	t.Cleanup(func() { _ = engBSetup.Close() })

	runC := createRun(t, store, "scope-c")
	attemptC := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	if err := store.WithTx(context.Background(), func(tx core.StoreTx) error {
		return tx.RecordAttemptIntent(context.Background(), runC.ID, attemptC)
	}); err != nil {
		t.Fatal(err)
	}

	runA := createRun(t, store, "scope-a")
	attemptA := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	execA := &gatedExecutor{admit: func(_, attemptID string) bool { return attemptID == string(attemptA.ID) }}
	engA, err := engine.Open(context.Background(), root, store, execA)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = engA.Close() }()
	if err := store.WithTx(context.Background(), func(tx core.StoreTx) error {
		return tx.RecordAttemptIntent(context.Background(), runA.ID, attemptA)
	}); err != nil {
		t.Fatal(err)
	}
	if err := engine.RecordIntentOnlyAttemptForTest(engA, runA.ID, attemptA); err != nil {
		t.Fatal(err)
	}

	if err := engA.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, runA.ID).State })

	if got := getRun(t, store, runB.ID).State; got != core.RunWaitingApproval {
		t.Fatalf("run B state = %q after A's Recover, want unchanged %q (B's decision must never be delivered by A's Reopen)", got, core.RunWaitingApproval)
	}
	if n, err := engine.CountApprovalNotificationsForTest(context.Background(), engBSetup, string(attemptB.ID)); err != nil {
		t.Fatal(err)
	} else if n != 0 {
		t.Fatalf("approval notifications for B = %d after A's Recover, want 0 (A must never Send B's reserved decision)", n)
	}
	if got := getRun(t, store, runC.ID).State; got != core.RunQueued {
		t.Fatalf("run C state = %q after A's Recover, want unchanged %q (C's Store-only intent must never be reconciled by A's Reopen)", got, core.RunQueued)
	}
}

// TestRecover_LaterStageCommittedWithoutProvenLaunchFailsClosed proves
// proveManagedLaunches fails closed when row's own worktree history
// already carries a commit for a stage beyond the proven launch
// prefix: durable evidence inconsistent with ownership's own evidence
// must never admit a reset/replay from a stale shorter prefix.
func TestRecover_LaterStageCommittedWithoutProvenLaunchFailsClosed(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "later-stage-committed")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	generation, err := ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}
	exec := &multiStepExecutor{steps: []string{"0/run_agent", "1/run_agent"}}
	eng, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	workDir := t.TempDir()
	engine.SetWorkDirForTest(eng, func(string) string { return workDir })
	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, generation); err != nil {
		t.Fatal(err)
	}
	reserveLaunchAt(t, root, string(attempt.ID), "0/run_agent", generation)
	if _, err := shimRunGit(workDir, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	if _, err := shimRunGit(workDir, "commit", "-q", "--allow-empty", "-m", "Onrise-Attempt: "+string(attempt.ID)+"\n\nOnrise-Stage: 1"); err != nil {
		t.Fatal(err)
	}

	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if n := exec.calls.Load(); n != 0 {
		t.Fatalf("executor calls = %d, want 0 (an unproven later-stage commit must never admit)", n)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunNeedsReconcile {
		t.Fatalf("run state = %q, want %q", got, core.RunNeedsReconcile)
	}
}
