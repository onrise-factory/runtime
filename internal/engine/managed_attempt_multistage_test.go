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
// proves recovering A admitted-only-A never delivers B's reserved
// decision nor reconciles C's Store-only intent, though one Recover
// pass walks every row in the shared store.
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
	// engBSetup stays open (lock held): B is actively served, not dead.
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
// proveManagedLaunches fails closed on a worktree commit for a stage
// beyond the proven launch prefix, rather than admit a stale prefix.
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

// newMultiStageManagedAt is newMultiStageManaged but binds the attempt
// against workDir (set via SetWorkDirForTest before binding, since
// BindManagedAttemptForTest -- like Start -- computes and persists
// WorkDir once, at bind time, never recomputing it later): needed by
// any test whose admission outcome actually depends on workDir's real
// git state, not just on ownership/launch-directory evidence.
func newMultiStageManagedAt(t *testing.T, name, workDir string) (root string, store core.Store, eng *engine.Engine, exec *multiStepExecutor, run core.Run, attempt core.Attempt, generation uint64) {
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
	engine.SetWorkDirForTest(eng, func(string) string { return workDir })
	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, generation); err != nil {
		t.Fatalf("bind: %v", err)
	}
	return
}

// writeInterruptedStepForTest writes pipeline/recovery_files.go's own
// stepFile directly (duplicating its wire format, not its package, to
// avoid a test-only import of pipeline from engine_test), so a test can
// simulate a crash between writeStep and the real fenced launch without
// ever running pipeline's own executor.
func writeInterruptedStepForTest(t *testing.T, root, runID, attemptID, kind, status string) {
	t.Helper()
	dir := filepath.Join(root, "runs", runID, "attempts", attemptID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"stage":"write","kind":"` + kind + `","status":"` + status + `"}`
	if err := os.WriteFile(filepath.Join(dir, "interrupted-step.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestRecover_LaterStageInProgressMarkerWithNoLaunchEvidenceFailsClosed
// proves the exact gap neither durableStageCommitted nor a launch
// directory can ever see: writeStep marks a later RunAgent stage
// in_progress before its real fenced launch runs, so a crash in that
// instant leaves no launch directory and no commit either. Must fail
// closed, not be mistaken for a clean, never-reached stage.
func TestRecover_LaterStageInProgressMarkerWithNoLaunchEvidenceFailsClosed(t *testing.T) {
	// A valid, empty git repo: isolates this test to the in_progress
	// marker check, since an unborn HEAD alone must never fail closed
	// (TestRecover_EmptyGitRepoForLaterStageStillAdmits below).
	workDir := t.TempDir()
	if _, err := shimRunGit(workDir, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	root, store, eng, exec, run, attempt, generation := newMultiStageManagedAt(t, "multistage-crash-before-commit", workDir)
	reserveLaunchAt(t, root, string(attempt.ID), "0/run_agent", generation)
	writeInterruptedStepForTest(t, root, run.ID, string(attempt.ID), "run_agent", "in_progress")

	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if n := exec.calls.Load(); n != 0 {
		t.Fatalf("executor calls = %d, want 0 (a later stage's in_progress marker with no launch evidence must never admit)", n)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunNeedsReconcile {
		t.Fatalf("run state = %q, want %q", got, core.RunNeedsReconcile)
	}
}

// TestRecover_LaterStageDoneMarkerWithoutLaunchEvidenceStillAdmits
// proves a leftover marker the executor itself already resolved
// (reset_done, not in_progress) never blocks an otherwise-legitimate
// unreached stage: only in_progress means a real fenced launch was
// about to start.
func TestRecover_LaterStageDoneMarkerWithoutLaunchEvidenceStillAdmits(t *testing.T) {
	workDir := t.TempDir()
	if _, err := shimRunGit(workDir, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	root, store, eng, exec, run, attempt, generation := newMultiStageManagedAt(t, "multistage-stale-done-marker", workDir)
	reserveLaunchAt(t, root, string(attempt.ID), "0/run_agent", generation)
	writeInterruptedStepForTest(t, root, run.ID, string(attempt.ID), "run_agent", "reset_done")

	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, run.ID).State })
	if n := exec.calls.Load(); n != 1 {
		t.Fatalf("executor calls = %d, want 1 (a resolved marker must never block an otherwise-legitimate unreached stage)", n)
	}
}

// TestRecover_UnreadableGitEvidenceForLaterStageFailsClosed proves
// durableStageCommitted's own fail-closed stance: once HEAD resolves,
// a log it genuinely can't read must never be mistaken for "not
// committed". A permission-denied loose object gives a real,
// deterministic way to make "rev-parse --verify HEAD" succeed (it
// only resolves refs) while "git log" itself fails trying to read
// that same commit's content.
func TestRecover_UnreadableGitEvidenceForLaterStageFailsClosed(t *testing.T) {
	workDir := t.TempDir()
	if _, err := shimRunGit(workDir, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	if _, err := shimRunGit(workDir, "commit", "-q", "--allow-empty", "-m", "unrelated"); err != nil {
		t.Fatal(err)
	}
	sha, err := shimRunGit(workDir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	objDir := filepath.Join(workDir, ".git", "objects", sha[:2])
	if err := os.Chmod(objDir, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(objDir, 0o700) }) //nolint:gosec // a git object dir needs its own exec bit to list; test-owned temp path
	root, store, eng, exec, run, attempt, generation := newMultiStageManagedAt(t, "multistage-unreadable-git", workDir)
	reserveLaunchAt(t, root, string(attempt.ID), "0/run_agent", generation)

	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if n := exec.calls.Load(); n != 0 {
		t.Fatalf("executor calls = %d, want 0 (unreadable git evidence for a later stage must never admit)", n)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunNeedsReconcile {
		t.Fatalf("run state = %q, want %q", got, core.RunNeedsReconcile)
	}
}

// TestRecover_EmptyGitRepoForLaterStageStillAdmits proves an unborn
// HEAD (a real worktree, genuinely never committed) is not confused
// with unreadable evidence: a legitimately unreached stage must still
// admit and replay.
func TestRecover_EmptyGitRepoForLaterStageStillAdmits(t *testing.T) {
	workDir := t.TempDir()
	if _, err := shimRunGit(workDir, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	root, store, eng, exec, run, attempt, generation := newMultiStageManagedAt(t, "multistage-empty-repo-unreached", workDir)
	reserveLaunchAt(t, root, string(attempt.ID), "0/run_agent", generation)

	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, run.ID).State })
	if n := exec.calls.Load(); n != 1 {
		t.Fatalf("executor calls = %d, want 1 (stage 1 is legitimately unreached, never committed; it must still admit and replay)", n)
	}
}

// TestRecover_CorruptedHeadWithStageEvidenceOnAnotherRefFailsClosed
// proves durableStageCommitted's rev-parse-failure branch: a corrupted
// HEAD (pointed at a branch that was never created) fails
// "rev-parse --verify -q HEAD" with the exact same exit code as a
// genuinely unborn repo (both exit 1 with -q's message suppressed), so
// the exit code alone can never tell the two apart. The stage-1
// commit here stays fully reachable through the original branch ref
// HEAD used to point to -- real evidence durableStageCommitted must
// not silently discard just because HEAD itself broke.
func TestRecover_CorruptedHeadWithStageEvidenceOnAnotherRefFailsClosed(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "corrupt-head-stage-evidence")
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
	// Point HEAD at a branch that was never created; the commit above
	// stays, untouched, on the branch HEAD used to point to.
	if err := os.WriteFile(filepath.Join(workDir, ".git", "HEAD"), []byte("ref: refs/heads/onrise-missing-branch\n"), 0o644); err != nil { //nolint:gosec // workDir is this test's own t.TempDir()
		t.Fatal(err)
	}
	if _, err := shimRunGit(workDir, "rev-parse", "--verify", "-q", "HEAD"); err == nil {
		t.Fatal("test setup: rev-parse HEAD must fail after corrupting HEAD, or this test proves nothing")
	}

	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if n := exec.calls.Load(); n != 0 {
		t.Fatalf("executor calls = %d, want 0 (a corrupted HEAD must never be mistaken for a never-committed worktree when the stage's own commit is still reachable on another ref)", n)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunNeedsReconcile {
		t.Fatalf("run state = %q, want %q", got, core.RunNeedsReconcile)
	}
}

// TestRecover_GitUnavailableForLaterStageFailsClosed proves the other
// half of the same rev-parse-failure branch: when git itself cannot
// even run (here, no "git" on PATH), that is not evidence of
// anything and must never be read as "nothing was committed." The
// failure is scoped to this test process only, via t.Setenv, which
// os/exec's own PATH lookup consults and which testing restores
// automatically once this test ends.
func TestRecover_GitUnavailableForLaterStageFailsClosed(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "git-unavailable-stage-evidence")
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
	// Hide git from this test process only, after the fixture above is
	// built with the real PATH; t.Setenv restores the real PATH once
	// this test ends, so nothing outside it ever sees the change.
	t.Setenv("PATH", t.TempDir())

	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if n := exec.calls.Load(); n != 0 {
		t.Fatalf("executor calls = %d, want 0 (an unusable git binary must never be mistaken for proof that nothing was committed)", n)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunNeedsReconcile {
		t.Fatalf("run state = %q, want %q", got, core.RunNeedsReconcile)
	}
}
