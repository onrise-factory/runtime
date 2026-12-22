package pipeline

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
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

// reapPollInterval and reapDeadline bound reapDescendant's WNOHANG
// poll, so a child that never becomes reapable fails loudly instead
// of hanging the suite. Declared here, without a build tag, so both
// recovery_reap_linux_test.go and this file's own
// assertGroupConfirmedEmpty see the same constants on every platform.
const (
	reapPollInterval = 10 * time.Millisecond
	reapDeadline     = 5 * time.Second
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

// managedAttemptFixture is the shared setup for every managed-attempt
// recovery scenario below: a running Pipeline spying on worktree resets,
// with attempts[0]'s own interrupted-step record already written at
// stepID. Returning spy, not manager, matches every call site's own use.
func managedAttemptFixture(t *testing.T, stepID string, attempts ...string) (*Pipeline, string, *countingWorktrees) {
	t.Helper()
	p, home, manager := recoveryFixture(t, core.RunRunning, attempts...)
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy
	if err := writeStep(home, "run1", attempts[0], interruptedStep{Stage: "write", Kind: core.StepRunAgent, StepID: stepID, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	return p, home, spy
}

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
	p, home, spy := managedAttemptFixture(t, testManagedStepID, "attempt1")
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
	p, home, spy := managedAttemptFixture(t, testManagedStepID, "attempt1")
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
	p, home, spy := managedAttemptFixture(t, testManagedStepID, "attempt1")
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
	p, home, spy := managedAttemptFixture(t, testManagedStepID, "attempt1")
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
	p, home, spy := managedAttemptFixture(t, testManagedStepID, "attempt1", "attempt2")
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
	p, home, spy := managedAttemptFixture(t, "", "attempt1")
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
	p, home, spy := managedAttemptFixture(t, testManagedStepID, "attempt1")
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

// TestRecover_EarlierAttemptUnverifiedOwnershipBlocksLaterReplayWithoutSignal
// proves Recover verifies every attempt's ownership evidence, not only the
// current interrupted one: attempt1 (earlier, no step record of its own)
// still has a live helper and agent, while attempt2's own interrupted step
// is otherwise ordinary and replay-safe. attempt2 must never be reset or
// replayed while attempt1's cleanup is still unproven, and -- because the
// cause is an earlier attempt, not attempt2's own step -- attempt2's step
// record is left exactly as it was: no reason or status signal written to
// it, only the run itself moved to needs_reconcile.
func TestRecover_EarlierAttemptUnverifiedOwnershipBlocksLaterReplayWithoutSignal(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1", "attempt2")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy

	helper, agent := liveProcess(t), liveProcess(t)
	beginRunningOwnership(t, home, "attempt1", helper, agent)

	if err := writeStep(home, "run1", "attempt2", interruptedStep{Stage: "write", Kind: core.StepRunAgent, StepID: testManagedStepID, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 0 {
		t.Fatalf("resets = %d, want 0 (attempt1's earlier ownership is still unverified)", spy.resets)
	}
	if !procs.IsAlive(helper.PID) || !procs.IsAlive(agent.PID) {
		t.Fatal("attempt1's live processes were signalled")
	}
	record, err := readStep(home, "run1", "attempt2")
	if err != nil {
		t.Fatal(err)
	}
	if record.Status != stepInProgress || record.Reason != "" {
		t.Fatalf("attempt2 record = %+v, want unchanged (no signal for an earlier attempt's uncertainty)", record)
	}
	if getRecoveryRun(t, p).State != core.RunNeedsReconcile {
		t.Fatalf("run state = %s, want %s", getRecoveryRun(t, p).State, core.RunNeedsReconcile)
	}
}

// TestRecover_CommitStepAfterCompletedAgentReplaysSafely proves the
// launch-match requirement inside verifyCurrentAttemptOwnership applies
// only to a genuinely interrupted run_agent step: attempt1's stage 0
// run_agent launch independently verifies as fully completed (dead
// helper, dead agent, no survivors), and the attempt was then
// interrupted one step later, at stage 0's own commit -- a different,
// non-agent StepID no launch could ever have recorded. Requiring
// commit's own StepID to name a launch would wrongly force
// reconciliation for an attempt that already proved its one agent
// launch safe; Recover must instead replay the commit step normally.
func TestRecover_CommitStepAfterCompletedAgentReplaysSafely(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy

	beginRunningOwnership(t, home, "attempt1", deadProcess(t), deadProcess(t)) // stage 0's own run_agent (testManagedStepID)

	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepCommit, StepID: "0/commit", Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 1 {
		t.Fatalf("resets = %d, want 1 (commit step after a completed, verified agent launch is replay-safe)", spy.resets)
	}
	record, err := readStep(home, "run1", "attempt1")
	if err != nil {
		t.Fatal(err)
	}
	if record.Status != stepResetDone {
		t.Fatalf("step status = %s, want %s", record.Status, stepResetDone)
	}
	if getRecoveryRun(t, p).State != core.RunRunning {
		t.Fatalf("run state = %s, want %s", getRecoveryRun(t, p).State, core.RunRunning)
	}
}

// TestRecover_MissingLaunchForReachedStageForcesReconcile proves pass 3
// review's blocker: attempt1's stage 0 run_agent launch still verifies
// safe, but the attempt's own last known step shows it then reached
// stage 1's commit -- which compositeExecutor's strictly sequential,
// per-attempt step order proves stage 1's own run_agent step must
// already have run. No launch directory exists for stage 1's run_agent
// at all (lost, or never durably recorded). Clearing stepID for a
// non-agent current step must never be read as "nothing else to check":
// Recover must still require durable evidence for every run_agent step
// this attempt's own progress proves it reached, not only whatever
// launch directories happen to remain, and fail closed when one is
// missing.
func TestRecover_MissingLaunchForReachedStageForcesReconcile(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy

	beginRunningOwnership(t, home, "attempt1", deadProcess(t), deadProcess(t)) // stage 0's own run_agent only

	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepCommit, StepID: "1/commit", Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 0 {
		t.Fatalf("resets = %d, want 0 (stage 1's own run_agent launch evidence is missing)", spy.resets)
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

// TestRecover_EarlierAttemptMissingLaunchForReachedStageBlocksLaterReplayWithoutSignal
// proves the same gap is guarded for an earlier attempt too, not only
// currentAttempt: attempt1's own last known step shows it reached stage
// 1's commit with no stage 1 run_agent launch evidence, while attempt2
// (current) has an ordinary, otherwise safe interrupted step. attempt2
// must never be reset or replayed, and -- the cause being attempt1's, not
// attempt2's own -- attempt2's step record is left exactly as it was.
func TestRecover_EarlierAttemptMissingLaunchForReachedStageBlocksLaterReplayWithoutSignal(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1", "attempt2")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy

	beginRunningOwnership(t, home, "attempt1", deadProcess(t), deadProcess(t))
	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepCommit, StepID: "1/commit", Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	if err := writeStep(home, "run1", "attempt2", interruptedStep{Stage: "write", Kind: core.StepRunAgent, StepID: testManagedStepID, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 0 {
		t.Fatalf("resets = %d, want 0 (attempt1's stage 1 run_agent evidence is missing)", spy.resets)
	}
	record, err := readStep(home, "run1", "attempt2")
	if err != nil {
		t.Fatal(err)
	}
	if record.Status != stepInProgress || record.Reason != "" {
		t.Fatalf("attempt2 record = %+v, want unchanged (no signal for an earlier attempt's uncertainty)", record)
	}
	if getRecoveryRun(t, p).State != core.RunNeedsReconcile {
		t.Fatalf("run state = %s, want %s", getRecoveryRun(t, p).State, core.RunNeedsReconcile)
	}
}

// TestRecover_InvalidStepIDProgressForcesReconcileWithoutSignal proves
// pass 4 review's blocker: reachedRunAgentStepIDs must reject a stepID
// whose own stage number is negative, non-canonical, non-numeric,
// overflows, is implausibly huge, or whose suffix disagrees with the
// step's own recorded Kind -- never parse only the numeric prefix and
// silently derive zero required launches for it, and never return a Go
// error that would abort Recover for every other attempt of this run.
// Each case must instead force needs_reconcile for attempt1 alone, with
// no reset, no replay, and no reason or status signal written to its own
// record -- it is attempt1's own evidence that is untrustworthy, not
// something safe to describe as "worktree changed" or "ownership
// unverified".
func TestRecover_InvalidStepIDProgressForcesReconcileWithoutSignal(t *testing.T) {
	cases := []struct {
		name   string
		stepID string
		kind   core.StepKind
	}{
		{"negative_stage", "-1/commit", core.StepCommit},
		{"noncanonical_plus_sign", "+0/commit", core.StepCommit},
		{"noncanonical_leading_zero", "00/commit", core.StepCommit},
		{"nonnumeric_stage", "abc/commit", core.StepCommit},
		{"overflow_stage", "99999999999999999999999999999/commit", core.StepCommit},
		{"implausibly_huge_stage", "100000000/commit", core.StepCommit},
		{"mismatched_kind_suffix", "0/push", core.StepCommit},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1")
			spy := &countingWorktrees{Manager: manager}
			p.options.Worktrees = spy
			beginRunningOwnership(t, home, "attempt1", deadProcess(t), deadProcess(t))
			if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: c.kind, StepID: c.stepID, Status: stepInProgress}); err != nil {
				t.Fatal(err)
			}

			if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
				t.Fatalf("Recover returned an error for invalid progress %q: %v (must force needs_reconcile instead)", c.stepID, err)
			}
			if spy.resets != 0 {
				t.Fatalf("resets = %d, want 0 (invalid step progress %q)", spy.resets, c.stepID)
			}
			record, err := readStep(home, "run1", "attempt1")
			if err != nil {
				t.Fatal(err)
			}
			if record.Status != stepInProgress || record.Reason != "" {
				t.Fatalf("record = %+v, want unchanged (no signal for invalid progress)", record)
			}
			if getRecoveryRun(t, p).State != core.RunNeedsReconcile {
				t.Fatalf("run state = %s, want %s", getRecoveryRun(t, p).State, core.RunNeedsReconcile)
			}
		})
	}
}

// TestRecover_EarlierAttemptInvalidStepIDProgressBlocksLaterReplayWithoutSignal
// proves the same guard applies to an earlier attempt, not only
// currentAttempt: attempt1's own last known step carries an invalid
// StepID (negative stage), while attempt2 (current) has an ordinary,
// otherwise safe interrupted step. attempt2 must never be reset or
// replayed, and its own record is left exactly as it was.
func TestRecover_EarlierAttemptInvalidStepIDProgressBlocksLaterReplayWithoutSignal(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1", "attempt2")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy

	beginRunningOwnership(t, home, "attempt1", deadProcess(t), deadProcess(t))
	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepCommit, StepID: "-1/commit", Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	if err := writeStep(home, "run1", "attempt2", interruptedStep{Stage: "write", Kind: core.StepRunAgent, StepID: testManagedStepID, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 0 {
		t.Fatalf("resets = %d, want 0 (attempt1's step progress is invalid)", spy.resets)
	}
	record, err := readStep(home, "run1", "attempt2")
	if err != nil {
		t.Fatal(err)
	}
	if record.Status != stepInProgress || record.Reason != "" {
		t.Fatalf("attempt2 record = %+v, want unchanged (no signal for an earlier attempt's invalid progress)", record)
	}
	if getRecoveryRun(t, p).State != core.RunNeedsReconcile {
		t.Fatalf("run state = %s, want %s", getRecoveryRun(t, p).State, core.RunNeedsReconcile)
	}
}


// TestRecover_OldLayoutReplaySafeSatisfiesExactlyOneReachedLaunch proves
// the pre-c794d75 layout's one record, once independently re-verified
// ReplaySafe, is demonstrable proof for the one run_agent launch this
// attempt's own progress proves it reached -- never forced to reconcile
// merely because the old layout has no LaunchesSubdir to list.
func TestRecover_OldLayoutReplaySafeSatisfiesExactlyOneReachedLaunch(t *testing.T) {
	p, home, spy := managedAttemptFixture(t, testManagedStepID, "attempt1") // "0/run_agent": exactly one reached launch
	beginRunningOwnershipAtAttemptDir(t, home, "attempt1", deadProcess(t), deadProcess(t))

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 1 {
		t.Fatalf("resets = %d, want 1 (old layout ReplaySafe proves this attempt's one reached launch)", spy.resets)
	}
	record, err := readStep(home, "run1", "attempt1")
	if err != nil {
		t.Fatal(err)
	}
	if record.Status != stepResetDone {
		t.Fatalf("step status = %s, want %s", record.Status, stepResetDone)
	}
	if getRecoveryRun(t, p).State != core.RunRunning {
		t.Fatalf("run state = %s, want %s", getRecoveryRun(t, p).State, core.RunRunning)
	}
}

// TestRecover_OldLayoutReplaySafeNeverProvesTwoReachedLaunches proves the
// companion safety half: the same old-layout single record, still
// ReplaySafe, must never be read as proof for two distinct stages' own
// run_agent launches at once -- attempt1's own last known step (stage
// 1's commit) proves it reached both stage 0's and stage 1's run_agent,
// and the old layout carries no memory of more than its one most recent
// launch.
func TestRecover_OldLayoutReplaySafeNeverProvesTwoReachedLaunches(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy
	beginRunningOwnershipAtAttemptDir(t, home, "attempt1", deadProcess(t), deadProcess(t))
	// reached = ["0/run_agent", "1/run_agent"]: stage 1's own commit proves
	// both stage 0's and stage 1's run_agent already ran.
	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepCommit, StepID: "1/commit", Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 0 {
		t.Fatalf("resets = %d, want 0 (one old-layout record can never prove two distinct launches)", spy.resets)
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

// TestRecover_EarlierGovernedUncertaintyBlocksLegacyStaleIdentitySweep
// proves attempt1's own unverified (live helper) ownership evidence
// blocks every further action on this run, including the legacy
// stale-identity sweep -- a real, live-process-affecting side effect --
// for attempt2, a plain legacy (non-governed) attempt of the very same
// run. Before the forcedWithoutSignal gate moved ahead of that sweep,
// attempt2's own recorded, genuinely live identity would already have
// been stopped and its identity file removed before attempt1's own
// uncertainty was ever checked.
func TestRecover_EarlierGovernedUncertaintyBlocksLegacyStaleIdentitySweep(t *testing.T) {
	p, home, _ := recoveryFixture(t, core.RunRunning, "attempt1", "attempt2")

	helper, agent := liveProcess(t), liveProcess(t)
	beginRunningOwnership(t, home, "attempt1", helper, agent) // governed, unverified: live helper

	identity := liveProcess(t)
	recordIdentity(t, home, "attempt2", identity) // plain legacy attempt, no ownership evidence at all

	if err := writeStep(home, "run1", "attempt2", interruptedStep{Stage: "write", Kind: core.StepRunAgent, StepID: testManagedStepID, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if !procs.IsAlive(identity.PID) {
		t.Fatal("attempt2's own legacy identity was stopped before attempt1's earlier uncertainty was resolved")
	}
	path, err := attemptFile(home, "run1", "attempt2", identitiesFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("attempt2's identity file was removed: %v", err)
	}
	record, err := readStep(home, "run1", "attempt2")
	if err != nil {
		t.Fatal(err)
	}
	if record.Status != stepInProgress || record.Reason != "" {
		t.Fatalf("attempt2 record = %+v, want unchanged", record)
	}
	if getRecoveryRun(t, p).State != core.RunNeedsReconcile {
		t.Fatalf("run state = %s, want %s", getRecoveryRun(t, p).State, core.RunNeedsReconcile)
	}
}

// TestRecover_EarlierGovernedUncertaintyBlocksStepResetDoneEarlyExit
// proves the same ordering fix applies to the stepResetDone early exit:
// attempt2's own step already reached stepResetDone (a prior Recover
// call already reset its worktree), which used to return nil
// immediately -- before ever checking attempt1's own earlier, still-
// unverified ownership evidence. That uncertainty must still move the
// run to needs_reconcile, never silently skipped because attempt2's own
// step already reached stepResetDone.
func TestRecover_EarlierGovernedUncertaintyBlocksStepResetDoneEarlyExit(t *testing.T) {
	p, home, _ := recoveryFixture(t, core.RunRunning, "attempt1", "attempt2")

	helper, agent := liveProcess(t), liveProcess(t)
	beginRunningOwnership(t, home, "attempt1", helper, agent)

	if err := writeStep(home, "run1", "attempt2", interruptedStep{Stage: "write", Kind: core.StepRunAgent, StepID: testManagedStepID, Status: stepResetDone}); err != nil {
		t.Fatal(err)
	}

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if !procs.IsAlive(helper.PID) || !procs.IsAlive(agent.PID) {
		t.Fatal("attempt1's live processes were signalled")
	}
	if getRecoveryRun(t, p).State != core.RunNeedsReconcile {
		t.Fatalf("run state = %s, want %s (earlier uncertainty must not be skipped by stepResetDone)", getRecoveryRun(t, p).State, core.RunNeedsReconcile)
	}
}

// TestRecover_NeedsReconcileRunBlockedByEarlierUnverifiedAttempt proves
// the fix for a run already parked at needs_reconcile: before this
// fix, that state alone routed straight into reconcileManagedEngine,
// skipping the earlier-attempt ownership sweep entirely. attempt1's
// own live helper must still block any admit-and-resume attempt here,
// exactly as it already blocks the legacy sweep for a run not yet in
// this state.
func TestRecover_NeedsReconcileRunBlockedByEarlierUnverifiedAttempt(t *testing.T) {
	p, home, _ := recoveryFixture(t, core.RunRunning, "attempt1")
	if err := p.options.Store.WithTx(context.Background(), func(tx core.StoreTx) error {
		run, err := tx.GetRun(context.Background(), "run1")
		if err != nil {
			return err
		}
		return tx.UpdateRunState(context.Background(), "run1", run.Version, core.RunNeedsReconcile)
	}); err != nil {
		t.Fatal(err)
	}

	helper, agent := liveProcess(t), liveProcess(t)
	beginRunningOwnership(t, home, "attempt1", helper, agent)
	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, StepID: testManagedStepID, Status: stepNeedsReconcile}); err != nil {
		t.Fatal(err)
	}

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if !procs.IsAlive(helper.PID) || !procs.IsAlive(agent.PID) {
		t.Fatal("a live helper's own process tree must never be signalled by recovery")
	}
	if getRecoveryRun(t, p).State != core.RunNeedsReconcile {
		t.Fatalf("run state = %s, want %s (stays parked, blocked by attempt1's own unverified evidence)", getRecoveryRun(t, p).State, core.RunNeedsReconcile)
	}
}

// waitForDescendantPID polls pidFile, written by a backgrounded shell
// job once it actually starts, until it has a PID in it -- bounded, not
// a fixed sleep, since the job's own start time is not otherwise
// observable from here.
func waitForDescendantPID(t *testing.T, pidFile string) int {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		data, err := os.ReadFile(pidFile) //nolint:gosec // test-only fixed path under t.TempDir
		if err == nil && len(strings.TrimSpace(string(data))) > 0 {
			pid, convErr := strconv.Atoi(strings.TrimSpace(string(data)))
			if convErr != nil {
				t.Fatal(convErr)
			}
			return pid
		}
		if time.Now().After(deadline) {
			t.Fatal("descendant pid was never written")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitForProcessGone polls procs.DefaultLookup until pid is confirmed
// gone, bounded, for assertions that need the dedicated helper process
// itself to have actually exited (not merely signalled).
func waitForProcessGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := procs.DefaultLookup(pid); errors.Is(err, procs.ErrProcessNotFound) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("process %d was never confirmed gone", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitForOwnershipPhase polls dir's own ownership record, bounded,
// until it reports phase: a process being gone is only a proxy for
// its last write having landed, so this re-reads the record itself,
// closing the gap a CI run once caught between the two.
func waitForOwnershipPhase(t *testing.T, dir, phase string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		lock, err := ownership.Acquire(context.Background(), dir)
		if err == nil {
			record, readErr := lock.Read()
			_ = lock.Close()
			if readErr == nil && record.Phase == phase {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("ownership record at %s never reached phase %q", dir, phase)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// stopLaunchForTest tears a LaunchHandle down through its own API,
// never a raw numeric signal: Run handles both "nothing happened yet"
// (stop, wait for real cleanup) and "already exited" (returns the
// stored report) the same way, so it is always safe to register
// unconditionally and never risks signalling a reused group.
func stopLaunchForTest(h *procs.LaunchHandle) {
	stopCtx, cancel := context.WithCancel(context.Background())
	cancel()
	h.Run(stopCtx, nil)
	h.Close()
}

// realHelperCustodyLaunch is the shared setup for the two tests below:
// a genuine procs.LaunchFenced launch at the exact LaunchDir/LaunchID
// a real production launch would use, so Recover's own ownership
// verification finds it exactly as production would. Never fakes a
// record.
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
	// exec, not a second plain "sleep 30": on dash (Ubuntu's /bin/sh,
	// unlike bash's own tail-call optimization) a trailing simple
	// command after an earlier backgrounded job still forks its own
	// child instead of replacing the shell, leaving a third, untracked
	// process in this group that this fixture's single pidFile can
	// never name or reap -- a real, CI-only zombie, not a PID-reuse
	// guess. exec keeps the leader itself alive as the trailing sleep,
	// on every shell, with exactly one child to track.
	agent := exec.Command("sh", "-c", "sleep 30 & echo $! > "+pidFile+"; exec sleep 30") //nolint:gosec // test-only: fixed script, no attacker-controlled input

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

	descendantPID = waitForDescendantPID(t, pidFile)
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

// TestRecover_RealPipelineHelperCustodyUnprovenReconcile proves a
// real, still-live helper blocks replay: Recover reaches
// needs_reconcile without signalling the leader or its descendant.
func TestRecover_RealPipelineHelperCustodyUnprovenReconcile(t *testing.T) {
	p, home, spy := managedAttemptFixture(t, testManagedStepID, "attempt1")
	h, descendantPID, _ := realHelperCustodyLaunch(t, home)

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 0 {
		t.Fatalf("resets = %d, want 0 (helper still holds custody)", spy.resets)
	}
	if !procs.IsAlive(h.PID()) {
		t.Fatal("live helper was signalled")
	}
	if !procs.IsAlive(descendantPID) {
		t.Fatal("recorded descendant was signalled while its helper is still alive")
	}
	if getRecoveryRun(t, p).State != core.RunNeedsReconcile {
		t.Fatalf("run state = %s, want %s", getRecoveryRun(t, p).State, core.RunNeedsReconcile)
	}
}

// TestRecover_RealPipelineHelperCustodyVerifiedCleanupBeforeReplay is
// the converse: once the real helper has genuinely finished (group
// empty, descendant deterministically reaped, record Complete),
// Recover may safely reset and replay.
func TestRecover_RealPipelineHelperCustodyVerifiedCleanupBeforeReplay(t *testing.T) {
	becomeSubreaperForTest(t)
	p, home, spy := managedAttemptFixture(t, testManagedStepID, "attempt1")
	h, descendantPID, helperPID := realHelperCustodyLaunch(t, home)

	stopCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if outcome := h.Run(stopCtx, nil); outcome.CleanupErr != nil {
		t.Fatal(outcome.CleanupErr)
	}
	if procs.IsAlive(descendantPID) {
		t.Fatal("test setup: descendant should have been signalled by real cleanup")
	}
	waitForProcessGone(t, helperPID)
	// groupIsEmpty's raw kill(-pgid, 0) check, unlike IsAlive, still
	// answers for an unreaped zombie; this blocks for a real reap.
	reapDescendant(t, descendantPID)
	dir, err := ownership.LaunchDir(home, "attempt1", testManagedStepID)
	if err != nil {
		t.Fatal(err)
	}
	waitForOwnershipPhase(t, dir, ownership.Complete)
	// Prove, deterministically and before Recover ever runs, that this
	// fixture's own owned children are reaped and the group is already
	// empty: a failure here names this test's own process tree, not
	// Recover, instead of surfacing only as a confusing resets count.
	assertGroupConfirmedEmpty(t, h.PID())

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 1 {
		logHelperCustodyRecoverDiagnostics(t, home, "attempt1", dir, h.PID())
		t.Fatalf("resets = %d, want 1 (cleanup is now genuinely verified)", spy.resets)
	}
	if getRecoveryRun(t, p).State != core.RunRunning {
		t.Fatalf("run state = %s, want %s", getRecoveryRun(t, p).State, core.RunRunning)
	}
}

// logHelperCustodyRecoverDiagnostics logs, read-only, which of
// Recover's own evidence disagreed once this test is already failing:
// the step file's Reason, the launch's ownership record, and the raw
// group signal still observable for the leader's pgid. Never affects
// pass/fail; only explains a CI-only failure not reproduced locally.
func logHelperCustodyRecoverDiagnostics(t *testing.T, home, attempt, launchDir string, leaderPID int) {
	t.Helper()
	if step, err := readStep(home, "run1", attempt); err == nil {
		t.Logf("diagnostic: step status=%q reason=%q", step.Status, step.Reason)
	} else {
		t.Logf("diagnostic: readStep error: %v", err)
	}
	if lock, err := ownership.Acquire(context.Background(), launchDir); err == nil {
		record, readErr := lock.Read()
		_ = lock.Close()
		if readErr == nil {
			t.Logf("diagnostic: ownership record phase=%q helper_pid=%d helper_start=%d agent_pid=%d agent_start=%d",
				record.Phase, record.HelperPID, record.HelperStart, record.AgentPID, record.AgentStart)
		} else {
			t.Logf("diagnostic: ownership read error: %v", readErr)
		}
	} else {
		t.Logf("diagnostic: ownership acquire error: %v", err)
	}
	t.Logf("diagnostic: kill(-%d, 0) = %v (ESRCH means the group this process can still see is empty)", leaderPID, syscall.Kill(-leaderPID, 0))
}

// assertGroupConfirmedEmpty polls, bounded, the same raw kill(-pgid, 0)
// existence check Recover's own reconcileSurvivingGroup uses -- ESRCH
// is the only way a group counts as empty -- never a /proc scan. It
// is a precondition on this test's own fixture, checked once before
// Recover runs, not a retry of the real assertion that follows it.
func assertGroupConfirmedEmpty(t *testing.T, pgid int) {
	t.Helper()
	deadline := time.Now().Add(reapDeadline)
	for {
		err := syscall.Kill(-pgid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("test setup: group %d not confirmed empty before Recover (kill(-pgid,0) = %v)", pgid, err)
		}
		time.Sleep(reapPollInterval)
	}
}

// cleanupHoldHelperOnce builds, once per test binary run, procs' own
// test-only cleanupholdhelper command with the procs_test_cleanup_hold
// build tag: a real, separate executable that, by importing
// internal/procs, gets the real re-exec dispatch plus, only because
// of that tag, the bounded cleanup-hold rendezvous. Under testdata,
// so no production or default gate build ever sees it.
var (
	cleanupHoldHelperOnce sync.Once
	cleanupHoldHelperPath string
	cleanupHoldHelperErr  error
)

func buildCleanupHoldHelper(t *testing.T) string {
	t.Helper()
	cleanupHoldHelperOnce.Do(func() {
		dir, err := os.MkdirTemp("", "cleanupholdhelper")
		if err != nil {
			cleanupHoldHelperErr = err
			return
		}
		out := filepath.Join(dir, "cleanupholdhelper")
		cmd := exec.Command("go", "build", "-tags", "procs_test_cleanup_hold", "-o", out, //nolint:gosec // test-only: fixed args, no attacker-controlled input
			"github.com/onrise-factory/runtime/internal/procs/testdata/cleanupholdhelper")
		if output, buildErr := cmd.CombinedOutput(); buildErr != nil {
			cleanupHoldHelperErr = fmt.Errorf("building cleanupholdhelper: %w: %s", buildErr, output)
			return
		}
		cleanupHoldHelperPath = out
	})
	if cleanupHoldHelperErr != nil {
		t.Fatal(cleanupHoldHelperErr)
	}
	return cleanupHoldHelperPath
}

// realHelperCustodyLaunchWithDyingLeader launches a real
// procs.LaunchFenced agent whose leader exits right after
// backgrounding a surviving descendant, with buildCleanupHoldHelper's
// executable standing in as the dedicated launch parent (via
// SetLaunchParentExecutableForTest), held via TestCleanupHoldFIFOEnv
// at the exact point past confirming the leader's exit but before
// signalling the group: leader dead, descendant alive, genuinely
// paused, never present in the module's own binary. Opening the hold
// FIFO for writing blocks until that real process's own rendezvous
// opens it for reading -- proof, not assumption. release unblocks it
// and is safe to call more than once.
func realHelperCustodyLaunchWithDyingLeader(t *testing.T, home string) (h *procs.LaunchHandle, descendantPID, helperPID int, release func()) {
	t.Helper()
	becomeSubreaperForTest(t)

	helperExe := buildCleanupHoldHelper(t)
	t.Cleanup(procs.SetLaunchParentExecutableForTest(helperExe))

	fifoPath := filepath.Join(t.TempDir(), "hold")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(procs.TestCleanupHoldFIFOEnv, fifoPath)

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
	agent := exec.Command("sh", "-c", "sleep 30 & echo $! > "+pidFile+"; exit 0") //nolint:gosec // test-only: fixed script, no attacker-controlled input

	launchCtx, cancelLaunch := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelLaunch()
	h, err = procs.LaunchFenced(launchCtx, probe, agent, dir, permit)
	if err != nil {
		t.Fatalf("LaunchFenced: %v", err)
	}
	t.Cleanup(func() { stopLaunchForTest(h) })
	if _, err := h.ResolveStartup(launchCtx); err != nil {
		t.Fatalf("ResolveStartup: %v", err)
	}

	descendantPID = waitForDescendantPID(t, pidFile)

	type openResult struct {
		f   *os.File
		err error
	}
	opened := make(chan openResult, 1)
	go func() {
		f, err := os.OpenFile(fifoPath, os.O_WRONLY, 0) //nolint:gosec // test-only fixed path under t.TempDir
		opened <- openResult{f, err}
	}()
	var hold *os.File
	select {
	case r := <-opened:
		if r.err != nil {
			t.Fatalf("opening cleanup hold fifo: %v", r.err)
		}
		hold = r.f
	case <-time.After(10 * time.Second):
		t.Fatal("real helper never reached the cleanup hold point")
	}

	if !procs.IsAlive(descendantPID) {
		t.Fatal("test setup: descendant died before recovery could observe it")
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
	helperPID = record.HelperPID

	release = func() {
		if hold == nil {
			return
		}
		_, _ = hold.Write([]byte{0})
		_ = hold.Close()
		hold = nil
	}
	t.Cleanup(release)
	return h, descendantPID, helperPID, release
}

// TestRecover_ManagedAttemptLiveHelperDeadLeaderLiveDescendantIsReconcileRequired
// lands in the real window between a leader's crash and its still-live
// helper's own cleanup, held open by realHelperCustodyLaunchWithDyingLeader --
// the real production path, genuinely paused, never raced. Recover
// must report ReconcileRequired and touch neither process.
func TestRecover_ManagedAttemptLiveHelperDeadLeaderLiveDescendantIsReconcileRequired(t *testing.T) {
	p, home, spy := managedAttemptFixture(t, testManagedStepID, "attempt1")
	_, descendantPID, _, _ := realHelperCustodyLaunchWithDyingLeader(t, home)

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 0 {
		t.Fatalf("resets = %d, want 0 (real helper's own cleanup is genuinely still held)", spy.resets)
	}
	if !procs.IsAlive(descendantPID) {
		t.Fatal("descendant was signalled while the real helper's own cleanup was held, unreleased")
	}
	if getRecoveryRun(t, p).State != core.RunNeedsReconcile {
		t.Fatalf("run state = %s, want %s", getRecoveryRun(t, p).State, core.RunNeedsReconcile)
	}
}

// TestRecover_ManagedAttemptDeadLeaderDescendantReapedAfterHeldCleanupReplaysSafely
// is the converse, on a fresh run (Recover treats RunNeedsReconcile as
// terminal, so this never chains onto the case above): once the held
// cleanup is released and finishes, Recover may safely replay.
func TestRecover_ManagedAttemptDeadLeaderDescendantReapedAfterHeldCleanupReplaysSafely(t *testing.T) {
	p, home, spy := managedAttemptFixture(t, testManagedStepID, "attempt1")
	h, descendantPID, helperPID, release := realHelperCustodyLaunchWithDyingLeader(t, home)

	release()
	if outcome := h.Run(context.Background(), nil); outcome.CleanupErr != nil {
		t.Fatal(outcome.CleanupErr)
	}
	// Run's report returning is not proof the real process has
	// finished committing its Complete record.
	waitForProcessGone(t, helperPID)
	reapDescendant(t, descendantPID)
	dir, err := ownership.LaunchDir(home, "attempt1", testManagedStepID)
	if err != nil {
		t.Fatal(err)
	}
	waitForOwnershipPhase(t, dir, ownership.Complete)

	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 1 {
		t.Fatalf("resets = %d, want 1 (real cleanup is now genuinely verified complete)", spy.resets)
	}
	if getRecoveryRun(t, p).State != core.RunRunning {
		t.Fatalf("run state = %s, want %s", getRecoveryRun(t, p).State, core.RunRunning)
	}
}
