package pipeline

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/procs"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
	"github.com/onrise-factory/runtime/internal/worktree"
)

func recoveryFixture(t *testing.T, state core.RunState, attempts ...string) (*Pipeline, string, *worktree.Manager) {
	t.Helper()
	ctx := context.Background()
	home, _, manager := repoFixture(t)
	store, err := sqlite.Open(ctx, sqlite.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	base := gitTest(t, filepath.Join(home, "worktrees", "run1"), "rev-parse", "HEAD")
	err = store.WithTx(ctx, func(tx core.StoreTx) error {
		if err := tx.CreateRun(ctx, core.Run{ID: "run1", Factory: "demo", State: core.RunQueued, CreatedAt: time.Now(), Version: 1}); err != nil {
			return err
		}
		for _, id := range attempts {
			if err := tx.RecordAttemptIntent(ctx, "run1", core.Attempt{ID: core.AttemptID(id), BaseCommit: base, StartedAt: time.Now()}); err != nil {
				return err
			}
		}
		if state == core.RunQueued {
			return nil
		}
		if err := tx.UpdateRunState(ctx, "run1", 1, core.RunRunning); err != nil {
			return err
		}
		if state == core.RunRunning {
			return nil
		}
		return tx.UpdateRunState(ctx, "run1", 2, state)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(Options{Home: home, Store: store, Worktrees: manager, Agent: &editingAgent{}, GitHub: &githubSpy{}, Owner: "o", Repo: "r", BaseBranch: "main", PRTitle: "title", IssueNumber: 1})
	if err != nil {
		t.Fatal(err)
	}
	return p, home, manager
}
func recordIdentity(t *testing.T, home, attempt string, ids ...procs.Identity) {
	t.Helper()
	path, err := attemptFile(home, "run1", attempt, identitiesFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := procs.SaveIdentities(&buf, ids); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}
func liveProcess(t *testing.T) procs.Identity {
	t.Helper()
	cmd := exec.Command("sleep", "30") //nolint:gosec // fixed test command
	handle, err := procs.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = handle.Stop(context.Background(), procs.StopOptions{}) })
	go func() { _, _ = handle.Wait() }()
	return handle.Identity()
}
func TestRecover_StopsMatchingIdentitiesAcrossAttempts(t *testing.T) {
	p, home, _ := recoveryFixture(t, core.RunRunning, "attempt1", "attempt2")
	first, second, untouched := liveProcess(t), liveProcess(t), liveProcess(t)
	recordIdentity(t, home, "attempt1", first)
	mismatched := untouched
	mismatched.StartTime++
	recordIdentity(t, home, "attempt2", second, mismatched)
	if err := p.Recover(context.Background(), LoadResult{}, "run1"); err != nil {
		t.Fatal(err)
	}
	if procs.IsAlive(first.PID) || procs.IsAlive(second.PID) {
		t.Fatal("recorded processes survived")
	}
	if !procs.IsAlive(untouched.PID) {
		t.Fatal("mismatched identity was stopped")
	}
	for _, id := range []string{"attempt1", "attempt2"} {
		path, _ := attemptFile(home, "run1", id, identitiesFile)
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("identity file %s remains: %v", id, err)
		}
	}
}
func TestRecover_NoStepRecordIsNoOp(t *testing.T) {
	p, home, _ := recoveryFixture(t, core.RunRunning, "attempt1")
	dir := filepath.Join(home, "worktrees", "run1")
	if err := os.WriteFile(filepath.Join(dir, "untracked"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.Recover(context.Background(), LoadResult{}, "run1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "untracked")); err != nil {
		t.Fatal(err)
	}
	var run core.Run
	_ = p.options.Store.WithTx(context.Background(), func(tx core.StoreTx) error {
		var err error
		run, err = tx.GetRun(context.Background(), "run1")
		return err
	})
	if run.State != core.RunRunning {
		t.Fatalf("state = %s", run.State)
	}
}
func recoveryLoad() LoadResult { return LoadResult{Factory: csfs.Factory{Name: "demo"}} }

var _ = reflect.DeepEqual

type countingWorktrees struct {
	*worktree.Manager
	resets   int
	failOnce bool
}

func (w *countingWorktrees) Reset(ctx context.Context, runID string) error {
	w.resets++
	if w.failOnce {
		w.failOnce = false
		return errors.New("reset unavailable")
	}
	return w.Manager.Reset(ctx, runID)
}
func TestRecover_ReplaySafeResetsToBaseOnce(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy
	dir := filepath.Join(home, "worktrees", "run1")
	base := gitTest(t, dir, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(dir, "stray"), []byte("dirty"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, StepID: testManagedStepID, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if p.options.Agent.(*editingAgent).calls != 0 {
		t.Fatal("recovery called agent")
	}
	if spy.resets != 1 || gitTest(t, dir, "rev-parse", "HEAD") != base {
		t.Fatalf("resets=%d, HEAD differs", spy.resets)
	}
	if _, err := os.Stat(filepath.Join(dir, "stray")); !os.IsNotExist(err) {
		t.Fatalf("dirty file remains: %v", err)
	}
	recordIdentity(t, home, "attempt1", procs.Identity{PID: 999999, StartTime: 1, GroupID: 999999})
	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	path, _ := attemptFile(home, "run1", "attempt1", identitiesFile)
	if spy.resets != 1 {
		t.Fatalf("second reset: %d", spy.resets)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("second sweep: %v", err)
	}
}

func humanRecoveryFixture(t *testing.T, state core.RunState) (*Pipeline, string, *countingWorktrees) {
	t.Helper()
	p, home, manager := recoveryFixture(t, state, "attempt1")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy
	p.options.StepLabel = func(k core.StepKind) (core.StepLabel, bool) {
		if k == core.StepRunAgent {
			return core.StepRequiresHuman, true
		}
		return k.Label()
	}
	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, StepID: testManagedStepID, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	return p, home, spy
}
func getRecoveryRun(t *testing.T, p *Pipeline) core.Run {
	t.Helper()
	var run core.Run
	err := p.options.Store.WithTx(context.Background(), func(tx core.StoreTx) error {
		var err error
		run, err = tx.GetRun(context.Background(), "run1")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return run
}
func TestRecover_RequiresHumanPersistsReasonAndFiles(t *testing.T) {
	p, home, spy := humanRecoveryFixture(t, core.RunRunning)
	dir := filepath.Join(home, "worktrees", "run1")
	if err := os.WriteFile(filepath.Join(dir, "tracked"), []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, dir, "add", "tracked")
	gitTest(t, dir, "commit", "-m", "tracked")
	if err := os.WriteFile(filepath.Join(dir, "tracked"), []byte("two"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "untracked"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	status, err := spy.Status(context.Background(), "run1")
	if err != nil {
		t.Fatal(err)
	}
	head := gitTest(t, dir, "rev-parse", "HEAD")
	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	record, err := readStep(home, "run1", "attempt1")
	if err != nil {
		t.Fatal(err)
	}
	if p.options.Agent.(*editingAgent).calls != 0 {
		t.Fatal("recovery called agent")
	}
	if getRecoveryRun(t, p).State != core.RunNeedsReconcile || record.Status != stepNeedsReconcile || record.Reason != "worktree changed by interrupted attempt attempt1" || !reflect.DeepEqual(record.Changed, status.Changed) || !reflect.DeepEqual(record.Untracked, status.Untracked) || spy.resets != 0 || gitTest(t, dir, "rev-parse", "HEAD") != head {
		t.Fatalf("record=%+v, status=%+v, resets=%d", record, status, spy.resets)
	}
}
func TestRecover_RequiresHumanSecondCallIsNoOp(t *testing.T) {
	p, home, spy := humanRecoveryFixture(t, core.RunRunning)
	for range 2 {
		if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
			t.Fatal(err)
		}
	}
	record, err := readStep(home, "run1", "attempt1")
	if err != nil {
		t.Fatal(err)
	}
	run := getRecoveryRun(t, p)
	if p.options.Agent.(*editingAgent).calls != 0 {
		t.Fatal("recovery called agent")
	}
	if run.State != core.RunNeedsReconcile || run.Version != 3 || spy.resets != 0 || record.Status != stepNeedsReconcile {
		t.Fatalf("run=%+v record=%+v resets=%d", run, record, spy.resets)
	}
}
func TestRecover_QueuedRunWithStepRecordReachesDecision(t *testing.T) {
	p, _, _ := humanRecoveryFixture(t, core.RunQueued)
	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	run := getRecoveryRun(t, p)
	if run.State != core.RunNeedsReconcile || run.Version != 3 {
		t.Fatalf("run=%+v", run)
	}
}
func TestRecover_BlockedRunIsSweptNotReset(t *testing.T) {
	p, home, spy := humanRecoveryFixture(t, core.RunBlocked)
	id := liveProcess(t)
	recordIdentity(t, home, "attempt1", id)
	head := gitTest(t, filepath.Join(home, "worktrees", "run1"), "rev-parse", "HEAD")
	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if procs.IsAlive(id.PID) || spy.resets != 0 || getRecoveryRun(t, p).State != core.RunBlocked || gitTest(t, filepath.Join(home, "worktrees", "run1"), "rev-parse", "HEAD") != head {
		t.Fatal("blocked run changed or process survived")
	}
}

func TestRecover_ResetFailureCanRetry(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1")
	spy := &countingWorktrees{Manager: manager, failOnce: true}
	p.options.Worktrees = spy
	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, StepID: testManagedStepID, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err == nil {
		t.Fatal("reset failure was ignored")
	}
	record, err := readStep(home, "run1", "attempt1")
	if err != nil || record.Status != stepInProgress {
		t.Fatalf("record=%+v err=%v", record, err)
	}
	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	record, err = readStep(home, "run1", "attempt1")
	if err != nil || record.Status != stepResetDone || spy.resets != 2 {
		t.Fatalf("record=%+v err=%v resets=%d", record, err, spy.resets)
	}
}

// beginRunningOwnership mints an ownership record under home for attempt,
// advanced through Reserved and Launching to Running -- a launch that
// reached a live agent but never reached verified, durably recorded
// cleanup (internal/procs's own Complete write, Factory #100). This is
// the on-disk shape a crash mid-run leaves behind: proof of the attempt
// is missing, not merely a dirty worktree. helper and agent carry each
// process's own PID and start time, so a caller can independently
// re-verify either one later exactly as procs.RecoverManagedAttempt
// does, rather than trusting the stored Phase.
// testManagedStepID matches the StepID these tests also give writeStep,
// for the one step ownership.LaunchDir(home, attempt, testManagedStepID)
// must resolve to the same launch directory as.
const testManagedStepID = "0/run_agent"

// beginRunningOwnershipAt is the shared dir/attemptID-level primitive for
// beginRunningOwnership and beginRunningOwnershipAtAttemptDir below.
func beginRunningOwnershipAt(t *testing.T, dir, attemptID string, helper, agent procs.Identity) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := ownership.Acquire(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	rec := ownership.Record{Attempt: attemptID, Generation: 1, Nonce: "n", HelperPID: helper.PID, HelperStart: helper.StartTime}
	if err := lock.Begin(rec); err != nil {
		t.Fatal(err)
	}
	rec.AgentPID = agent.PID
	rec.AgentStart = agent.StartTime
	if err := lock.Running(rec); err != nil {
		t.Fatal(err)
	}
}

func beginRunningOwnership(t *testing.T, home, attempt string, helper, agent procs.Identity) {
	t.Helper()
	dir, err := ownership.LaunchDir(home, attempt, testManagedStepID)
	if err != nil {
		t.Fatal(err)
	}
	id, err := ownership.LaunchID(attempt, testManagedStepID)
	if err != nil {
		t.Fatal(err)
	}
	beginRunningOwnershipAt(t, dir, id, helper, agent)
}

// beginRunningOwnershipAtAttemptDir plants the pre-c794d75 layout: one
// record directly at AttemptDir, not under LaunchesSubdir.
func beginRunningOwnershipAtAttemptDir(t *testing.T, home, attempt string, helper, agent procs.Identity) {
	t.Helper()
	beginRunningOwnershipAt(t, ownership.AttemptDir(home, attempt), attempt, helper, agent)
}

// deadProcess starts and fully reaps a process, returning the Identity it
// held while alive: a PID+start-time pair that independent re-verification
// (procs.DefaultLookup) must now report gone, simulating a helper or agent
// that crashed before this restart.
func deadProcess(t *testing.T) procs.Identity {
	t.Helper()
	cmd := exec.Command("true") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	handle, err := procs.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	id := handle.Identity()
	if _, err := handle.Wait(); err != nil {
		t.Fatal(err)
	}
	return id
}

// TestRecover_ManagedAttemptLiveHelperPreservesLeaderAndReconciles is
// Factory #100's own "unproven needs_reconcile, no signal" half of
// leader-exit proof: attempt1's dedicated launch parent is still alive, so
// it may still be mid-cleanup on its own -- this restart must never
// duplicate or race that helper's own eventual signal. The run must move
// to needs_reconcile without ever being replayed, and both the helper and
// the still-live process recorded for attempt1 must survive Recover
// completely untouched.
func TestRecover_ManagedAttemptLiveHelperPreservesLeaderAndReconciles(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy
	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, StepID: testManagedStepID, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	helper, agent := liveProcess(t), liveProcess(t)
	beginRunningOwnership(t, home, "attempt1", helper, agent)

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 0 {
		t.Fatalf("resets = %d, want 0 (no replay without proof)", spy.resets)
	}
	if !procs.IsAlive(helper.PID) {
		t.Fatal("live helper was signalled")
	}
	if !procs.IsAlive(agent.PID) {
		t.Fatal("recorded process was signalled while its helper is still alive")
	}
	record, err := readStep(home, "run1", "attempt1")
	if err != nil {
		t.Fatal(err)
	}
	if record.Status != stepNeedsReconcile {
		t.Fatalf("step status = %s, want %s", record.Status, stepNeedsReconcile)
	}
	if getRecoveryRun(t, p).State != core.RunNeedsReconcile {
		t.Fatalf("run state = %s, want %s", getRecoveryRun(t, p).State, core.RunNeedsReconcile)
	}
}

// TestRecover_ManagedAttemptOldLayoutRecordAtAttemptDirStillVerified proves
// the pre-c794d75 layout (one record directly at AttemptDir) is still
// independently re-verified, not bypassed by today's per-launch lookup.
func TestRecover_ManagedAttemptOldLayoutRecordAtAttemptDirStillVerified(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy
	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, StepID: testManagedStepID, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	helper, agent := liveProcess(t), liveProcess(t)
	beginRunningOwnershipAtAttemptDir(t, home, "attempt1", helper, agent)

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 0 {
		t.Fatalf("resets = %d, want 0 (no replay without proof for the pre-launches-subdir layout)", spy.resets)
	}
	if !procs.IsAlive(helper.PID) || !procs.IsAlive(agent.PID) {
		t.Fatal("a process recorded under the old layout was signalled")
	}
	if getRecoveryRun(t, p).State != core.RunNeedsReconcile {
		t.Fatalf("run state = %s, want %s", getRecoveryRun(t, p).State, core.RunNeedsReconcile)
	}
}

// TestRecover_ManagedAttemptMissingExpectedLaunchForcesReconcile proves a
// stepID naming a launch its own LaunchesSubdir evidence lacks, while a
// different launch of the same attempt does have evidence, is
// inconsistent and never silently treated as safe to replay.
func TestRecover_ManagedAttemptMissingExpectedLaunchForcesReconcile(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy
	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, StepID: testManagedStepID, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	otherDir, err := ownership.LaunchDir(home, "attempt1", "1/other_step")
	if err != nil {
		t.Fatal(err)
	}
	otherID, err := ownership.LaunchID("attempt1", "1/other_step")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(otherDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ownership.Reserve(context.Background(), otherDir, ownership.Record{Attempt: otherID, Generation: 1, Nonce: "n", HelperPID: os.Getpid(), HelperStart: 1}); err != nil {
		t.Fatal(err)
	}

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 0 {
		t.Fatalf("resets = %d, want 0 (current step's own launch evidence is missing)", spy.resets)
	}
	if getRecoveryRun(t, p).State != core.RunNeedsReconcile {
		t.Fatalf("run state = %s, want %s", getRecoveryRun(t, p).State, core.RunNeedsReconcile)
	}
}

// TestRecover_ManagedAttemptDeadHelperLiveAgentPreservesLeaderAndReconciles
// proves a surviving agent is preserved (no check-then-kill) and reconciled.
func TestRecover_ManagedAttemptDeadHelperLiveAgentPreservesLeaderAndReconciles(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy
	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, StepID: testManagedStepID, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	helper, survivor := deadProcess(t), liveProcess(t)
	beginRunningOwnership(t, home, "attempt1", helper, survivor)

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if run := getRecoveryRun(t, p); spy.resets != 0 || run.State != core.RunNeedsReconcile || !procs.IsAlive(survivor.PID) {
		t.Fatalf("resets=%d state=%s survivorAlive=%v, want 0/needs_reconcile/true", spy.resets, run.State, procs.IsAlive(survivor.PID))
	}
}

// TestRecover_ManagedAttemptMalformedOldLayoutRecordForcesReconcile proves
// corrupt old-layout JSON reconciles instead of blocking attempt2's sweep.
func TestRecover_ManagedAttemptMalformedOldLayoutRecordForcesReconcile(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1", "attempt2")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy
	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, StepID: testManagedStepID, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	beginRunningOwnershipAtAttemptDir(t, home, "attempt1", liveProcess(t), liveProcess(t))
	recordPath := filepath.Join(ownership.AttemptDir(home, "attempt1"), "ownership.json")
	if err := os.WriteFile(recordPath, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	stale := liveProcess(t)
	recordIdentity(t, home, "attempt2", stale)

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	run := getRecoveryRun(t, p)
	if spy.resets != 0 || run.State != core.RunNeedsReconcile || procs.IsAlive(stale.PID) {
		t.Fatalf("resets=%d state=%s staleAlive=%v, want 0/needs_reconcile/false", spy.resets, run.State, procs.IsAlive(stale.PID))
	}
}

// TestRecover_ManagedAttemptNeverLaunchedReplaysNormally proves the
// other half: an attempt whose ownership evidence shows it never
// crossed launch authorization (still Reserved) is independently safe
// -- nothing was ever started, so there is nothing to prove cleanup for
// -- and Recover replays it exactly as an ordinary replay-safe step,
// the same as TestRecover_ReplaySafeResetsToBaseOnce.
func TestRecover_ManagedAttemptNeverLaunchedReplaysNormally(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy
	dir, err := ownership.LaunchDir(home, "attempt1", testManagedStepID)
	if err != nil {
		t.Fatal(err)
	}
	id, err := ownership.LaunchID("attempt1", testManagedStepID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ownership.Reserve(context.Background(), dir, ownership.Record{Attempt: id, Generation: 1, Nonce: "n", HelperPID: os.Getpid(), HelperStart: 1}); err != nil {
		t.Fatal(err)
	}
	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, StepID: testManagedStepID, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 1 {
		t.Fatalf("resets = %d, want 1 (fenced-never-launched attempt still replays)", spy.resets)
	}
	if getRecoveryRun(t, p).State != core.RunRunning {
		t.Fatalf("run state = %s, want %s", getRecoveryRun(t, p).State, core.RunRunning)
	}
}

// TestRecover_ManagedAttemptMissingStepIDStillVerifiesEveryLaunch proves an
// interrupted step record written before StepID existed -- the legacy,
// pre-Factory-#100-Gate-2 shape -- does not silently bypass both ownership
// verification (which keys off StepID) and the legacy numeric sweep (which
// skips any attempt that already has ownership evidence on disk). With no
// StepID to name one specific launch, Recover must still find and verify
// every launch this attempt's own ownership.AttemptDir has ever recorded,
// exactly as it would with StepID set: a live helper here must still block
// replay and leave both processes alone.
func TestRecover_ManagedAttemptMissingStepIDStillVerifiesEveryLaunch(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy
	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, StepID: "", Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	helper, agent := liveProcess(t), liveProcess(t)
	beginRunningOwnership(t, home, "attempt1", helper, agent)

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 0 {
		t.Fatalf("resets = %d, want 0 (no replay without proof for a legacy-recorded step)", spy.resets)
	}
	if !procs.IsAlive(helper.PID) {
		t.Fatal("live helper was signalled")
	}
	if !procs.IsAlive(agent.PID) {
		t.Fatal("recorded process was signalled while its helper is still alive")
	}
	record, err := readStep(home, "run1", "attempt1")
	if err != nil {
		t.Fatal(err)
	}
	if record.Status != stepNeedsReconcile {
		t.Fatalf("step status = %s, want %s", record.Status, stepNeedsReconcile)
	}
	if getRecoveryRun(t, p).State != core.RunNeedsReconcile {
		t.Fatalf("run state = %s, want %s", getRecoveryRun(t, p).State, core.RunNeedsReconcile)
	}
}

// leaderExitsLeavingDescendant starts a group leader that backgrounds one
// child and exits immediately, leaving that child alive as an orphaned
// member of the leader's own pgid -- the group a crashed agent leaves
// behind when it dies before its own descendant does. It returns the
// leader's own Identity, already fully reaped, and the descendant's PID.
func leaderExitsLeavingDescendant(t *testing.T) (leader procs.Identity, descendantPID int) {
	t.Helper()
	pidFile := filepath.Join(t.TempDir(), "descendant.pid")
	cmd := exec.Command("sh", "-c", "sleep 30 & echo $! > "+pidFile+"; exit 0") //nolint:gosec // test-only: fixed script, no attacker-controlled input
	handle, err := procs.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	leader = handle.Identity()
	t.Cleanup(func() { _ = syscall.Kill(-leader.PID, syscall.SIGKILL) })
	if _, err := handle.Wait(); err != nil {
		t.Fatal(err)
	}
	var data []byte
	for range 100 {
		data, err = os.ReadFile(pidFile) //nolint:gosec // test-only fixed path under t.TempDir()
		if err == nil && len(strings.TrimSpace(string(data))) > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatal(err)
	}
	return leader, pid
}

// TestRecover_ManagedAttemptDeadLeaderLiveDescendantIsReconcileRequired is
// the other shape of leader-exit proof: the crash kills the agent leader
// itself, not just its helper, but a descendant it spawned survives. A
// numeric pgid recheck can never tell this real, harmless case apart from
// one where the OS has reused the leader's PID for an unrelated, already-
// exited process (procs.RecoverManagedAttempt's own doc), so Recover must
// move to needs_reconcile with no signal sent rather than guess -- this
// real descendant stays alive as proof.
func TestRecover_ManagedAttemptDeadLeaderLiveDescendantIsReconcileRequired(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy
	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, StepID: testManagedStepID, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	leader, descendantPID := leaderExitsLeavingDescendant(t)
	if procs.IsAlive(leader.PID) {
		t.Fatal("test setup: leader did not exit")
	}
	if !procs.IsAlive(descendantPID) {
		t.Fatal("test setup: descendant did not survive its leader")
	}
	beginRunningOwnership(t, home, "attempt1", deadProcess(t), leader)

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 0 {
		t.Fatalf("resets = %d, want 0 (no stable authority to prove cleanup)", spy.resets)
	}
	if !procs.IsAlive(descendantPID) {
		t.Fatal("descendant was signalled with no stable authority over its group")
	}
	if getRecoveryRun(t, p).State != core.RunNeedsReconcile {
		t.Fatalf("run state = %s, want %s", getRecoveryRun(t, p).State, core.RunNeedsReconcile)
	}
}

// TestRecover_ManagedAttemptLiveHelperDeadLeaderLiveDescendantIsReconcileRequired
// is a real restart landing in the exact window between an agent
// leader's own crash and its still-live, real dedicated helper's own
// cleanup of it -- leader already dead, its descendant still alive,
// cleanup not yet started -- built deterministically
// (leaderExitsLeavingDescendant's own "exit 0" already fully reaped the
// leader before this ever runs) rather than raced against a real
// helper's own unpredictable timing. The live-helper gate must still
// fire first and send nothing to either the leader or its descendant.
func TestRecover_ManagedAttemptLiveHelperDeadLeaderLiveDescendantIsReconcileRequired(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy
	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, StepID: testManagedStepID, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	leader, descendantPID := leaderExitsLeavingDescendant(t)
	beginRunningOwnership(t, home, "attempt1", liveProcess(t), leader)

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 0 {
		t.Fatalf("resets = %d, want 0 (helper still holds custody)", spy.resets)
	}
	if !procs.IsAlive(descendantPID) {
		t.Fatal("descendant was signalled while the helper still holds custody")
	}
	if getRecoveryRun(t, p).State != core.RunNeedsReconcile {
		t.Fatalf("run state = %s, want %s", getRecoveryRun(t, p).State, core.RunNeedsReconcile)
	}
}

// realHelperCustodyLaunch is the shared setup for both pipeline-level
// helper-custody tests below: a genuine procs.LaunchFenced launch -- a
// real dedicated helper, a real agent leader, and a real surviving
// descendant in the agent's own group -- at the exact LaunchDir/LaunchID
// a real production launch of attempt1/testManagedStepID would use, so
// Pipeline.Recover's own verifyCurrentAttemptOwnership finds it exactly
// as it would in production. It never fakes an ownership record.
func realHelperCustodyLaunch(t *testing.T, home string) (h *procs.LaunchHandle, descendantPID, helperPID int) {
	t.Helper()
	dir, err := ownership.LaunchDir(home, "attempt1", testManagedStepID)
	if err != nil {
		t.Fatal(err)
	}
	launchID, err := ownership.LaunchID("attempt1", testManagedStepID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	permit := ownership.Record{Attempt: launchID, Generation: 1, Nonce: "n"}

	probe, err := procs.DefaultProbe()
	if err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(t.TempDir(), "descendant.pid")
	agent := exec.Command("sh", "-c", "sleep 30 & echo $! > "+pidFile+"; sleep 30") //nolint:gosec // test-only: fixed script, no attacker-controlled input

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	h, err = procs.LaunchFenced(ctx, probe, agent, dir, permit)
	if err != nil {
		t.Fatalf("LaunchFenced: %v", err)
	}
	t.Cleanup(func() { stopLaunchForTest(h) })
	if _, err := h.ResolveStartup(ctx); err != nil {
		t.Fatalf("ResolveStartup: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		data, readErr := os.ReadFile(pidFile) //nolint:gosec // test-only fixed path under t.TempDir
		if readErr == nil && len(strings.TrimSpace(string(data))) > 0 {
			descendantPID, err = strconv.Atoi(strings.TrimSpace(string(data)))
			if err != nil {
				t.Fatal(err)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("descendant pid was never written")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !procs.IsAlive(h.PID()) || !procs.IsAlive(descendantPID) {
		t.Fatal("test setup: leader or descendant is not alive")
	}

	lock, err := ownership.Acquire(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	record, err := lock.Read()
	_ = lock.Close()
	if err != nil {
		t.Fatal(err)
	}
	return h, descendantPID, record.HelperPID
}

// waitForProcessGone polls procs.DefaultLookup until pid is
// independently confirmed gone, bounded by a deadline: a real restart
// never runs microseconds after a crash, so this closes the gap
// between the launch parent's final reply and that same process
// actually finishing its own exit, deterministically instead of
// relying on timing.
func waitForProcessGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := procs.DefaultLookup(pid); errors.Is(err, procs.ErrProcessNotFound) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("pid %d was never confirmed gone", pid)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// stopLaunchForTest tears a LaunchHandle down through its own API, never
// a raw numeric signal of this test's own: Run already handles "nothing
// has happened yet" (requests a stop and waits for the real dedicated
// helper's own confirmed cleanup, which reaches every group member,
// descendants included) and "the leader already crashed and Run already
// returned" (returns the stored report immediately -- Run may be called
// repeatedly) with the same call, so a cleanup registered unconditionally
// right after launch is always correct and never risks signalling a
// group that is already gone or that another process has since reused.
func stopLaunchForTest(h *procs.LaunchHandle) {
	stopCtx, cancel := context.WithCancel(context.Background())
	cancel()
	h.Run(stopCtx, nil)
	h.Close()
}

// TestRecover_RealPipelineHelperCustodyUnprovenReconcile is Factory
// #100 Gate 2's unproven case at the level Definition-of-done item 2
// actually requires: the real pipeline entrypoint (Recover), not
// procs.RecoverManagedAttempt called directly, against a genuine
// procs.LaunchFenced launch. While the real dedicated helper is alive
// and has done nothing yet, a real restart must move the run to
// needs_reconcile and send nothing to either the real leader or its
// real surviving descendant.
func TestRecover_RealPipelineHelperCustodyUnprovenReconcile(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy
	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, StepID: testManagedStepID, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	h, descendantPID, _ := realHelperCustodyLaunch(t, home)

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 0 {
		t.Fatalf("resets = %d, want 0", spy.resets)
	}
	if !procs.IsAlive(h.PID()) || !procs.IsAlive(descendantPID) {
		t.Fatal("a process was signalled while the helper still holds custody")
	}
	if getRecoveryRun(t, p).State != core.RunNeedsReconcile {
		t.Fatalf("run state = %s, want %s", getRecoveryRun(t, p).State, core.RunNeedsReconcile)
	}
}

// TestRecover_RealPipelineHelperCustodyVerifiedCleanupBeforeReplay is
// Factory #100 Definition-of-done item 2's positive case, through the
// real pipeline entrypoint against the same genuine procs.LaunchFenced
// launch: the agent leader is killed outright, and the still-live
// helper's own independent cleanup -- its own wait4 observation of its
// direct child and its own self-recorded group, never a restart's
// numeric guess -- verifiably empties the group *before* Recover is
// ever called. Only then does a real restart replay.
func TestRecover_RealPipelineHelperCustodyVerifiedCleanupBeforeReplay(t *testing.T) {
	becomeSubreaperForTest(t)
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy
	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, StepID: testManagedStepID, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	h, descendantPID, helperPID := realHelperCustodyLaunch(t, home)

	// The agent leader crashes. The descendant survives it.
	if err := syscall.Kill(h.PID(), syscall.SIGKILL); err != nil {
		t.Fatalf("killing agent leader: %v", err)
	}
	outcome := h.Run(context.Background(), nil)
	if outcome.CleanupErr != nil {
		t.Fatalf("helper custody cleanup: %+v", outcome)
	}
	if procs.IsAlive(descendantPID) {
		t.Fatal("descendant survived its leader's crash despite verified helper cleanup")
	}
	// h.Run returns once the helper's final reply is sent, which races
	// that same, now-exiting process actually finishing; a real restart
	// never runs microseconds after a crash, so wait for that instead
	// of asserting against a transient gap.
	waitForProcessGone(t, helperPID)
	// IsAlive above already tolerates an unreaped zombie, but
	// groupIsEmpty's own raw kill(-pgid, 0) check -- the one
	// RecoverManagedAttempt actually uses -- does not: a genuinely dead
	// descendant still answers that probe until something reaps it.
	// becomeSubreaperForTest made this process the descendant's parent
	// once the agent died, so this blocks for a real, deterministic
	// reap, never a timing guess.
	reapDescendant(t, descendantPID)

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 1 {
		t.Fatalf("resets = %d, want 1 (verified-clean attempt still replays)", spy.resets)
	}
	if getRecoveryRun(t, p).State != core.RunRunning {
		t.Fatalf("run state = %s, want %s", getRecoveryRun(t, p).State, core.RunRunning)
	}
}
