//go:build linux || darwin

package procs

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/ownership"
)

func beginManagedRecord(t *testing.T, dir string, helper, agent Identity) {
	t.Helper()
	lock, err := ownership.Acquire(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	r := ownership.Record{Attempt: filepath.Base(dir), Generation: 1, Nonce: "n", HelperPID: helper.PID, HelperStart: helper.StartTime}
	if err := lock.Begin(r); err != nil {
		t.Fatal(err)
	}
	r.AgentPID, r.AgentStart = agent.PID, agent.StartTime
	if err := lock.Running(r); err != nil {
		t.Fatal(err)
	}
}

func liveManagedRecoveryProcess(t *testing.T) Identity {
	t.Helper()
	cmd := exec.Command("sleep", "30") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	handle, err := Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = handle.Stop(context.Background(), StopOptions{}) })
	go func() { _, _ = handle.Wait() }()
	return handle.Identity()
}

func deadManagedRecoveryProcess(t *testing.T) Identity {
	t.Helper()
	cmd := exec.Command("true") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	handle, err := Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	id := handle.Identity()
	if _, err := handle.Wait(); err != nil {
		t.Fatal(err)
	}
	return id
}

// TestRecoverManagedAttempt_NeverLaunchedIsReplaySafe proves an attempt
// still Reserved (never crossed launch authorization) is independently
// safe to replay, delegating to the already-reviewed ownership.Recover
// fencing semantics.
func TestRecoverManagedAttempt_NeverLaunchedIsReplaySafe(t *testing.T) {
	dir := t.TempDir()
	if err := ownership.Reserve(context.Background(), dir, ownership.Record{Attempt: filepath.Base(dir), Generation: 1, Nonce: "n", HelperPID: 1, HelperStart: 1}); err != nil {
		t.Fatal(err)
	}
	decision, err := RecoverManagedAttempt(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if decision != ReplaySafe {
		t.Fatalf("decision = %v, want ReplaySafe", decision)
	}
}

// TestRecoverManagedAttempt_LiveHelperIsReconcileRequiredWithoutSignal
// proves a live helper is never raced or duplicated: the function must
// return ReconcileRequired and leave both processes alone.
func TestRecoverManagedAttempt_LiveHelperIsReconcileRequiredWithoutSignal(t *testing.T) {
	dir := t.TempDir()
	helper, agent := liveManagedRecoveryProcess(t), liveManagedRecoveryProcess(t)
	beginManagedRecord(t, dir, helper, agent)

	decision, err := RecoverManagedAttempt(context.Background(), dir)
	if decision != ReconcileRequired {
		t.Fatalf("decision = %v, want ReconcileRequired", decision)
	}
	if !errors.Is(err, ErrLiveHelper) {
		t.Fatalf("err = %v, want ErrLiveHelper", err)
	}
	if !IsAlive(helper.PID) || !IsAlive(agent.PID) {
		t.Fatal("a process was signalled while the helper is still alive")
	}
}

// TestRecoverManagedAttempt_DeadHelperDeadAgentIsReplaySafe proves that
// when both the helper and its agent are independently confirmed gone,
// nothing needs to be signalled and replay is safe.
func TestRecoverManagedAttempt_DeadHelperDeadAgentIsReplaySafe(t *testing.T) {
	dir := t.TempDir()
	beginManagedRecord(t, dir, deadManagedRecoveryProcess(t), deadManagedRecoveryProcess(t))

	decision, err := RecoverManagedAttempt(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if decision != ReplaySafe {
		t.Fatalf("decision = %v, want ReplaySafe", decision)
	}
}

// TestRecoverManagedAttempt_DeadHelperLiveAgentIsReconcileRequiredWithoutSignal
// proves a surviving agent is preserved like a live helper: no check-then-kill.
func TestRecoverManagedAttempt_DeadHelperLiveAgentIsReconcileRequiredWithoutSignal(t *testing.T) {
	dir := t.TempDir()
	survivor := liveManagedRecoveryProcess(t)
	beginManagedRecord(t, dir, deadManagedRecoveryProcess(t), survivor)

	decision, err := RecoverManagedAttempt(context.Background(), dir)
	if decision != ReconcileRequired || !errors.Is(err, ErrLiveHelper) || !IsAlive(survivor.PID) {
		t.Fatalf("decision=%v err=%v survivorAlive=%v, want ReconcileRequired/ErrLiveHelper/true", decision, err, IsAlive(survivor.PID))
	}
}

// leaderExitsLeavingDescendant starts a group leader that backgrounds one
// child and exits immediately, leaving that child alive as an orphaned
// member of the leader's own pgid -- the group a crashed agent leaves
// behind when it dies before its own descendant does. It returns the
// leader's Identity, already fully reaped (DefaultLookup must report it
// gone), and the descendant's PID.
func leaderExitsLeavingDescendant(t *testing.T) (leader Identity, descendantPID int) {
	t.Helper()
	pidFile := filepath.Join(t.TempDir(), "descendant.pid")
	cmd := exec.Command("sh", "-c", "sleep 30 & echo $! > "+pidFile+"; exit 0") //nolint:gosec // test-only: fixed script, no attacker-controlled input
	handle, err := Start(cmd)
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

// TestRecoverManagedAttempt_DeadLeaderLiveDescendantIsReconcileRequiredWithoutSignal
// is the real, unfaked case reconcileSurvivingGroup's comment explains: the
// recorded leader PID is independently confirmed gone, but a descendant
// it spawned is still alive in its own group. The OS could have handed
// that same PID to an unrelated process that itself also already exited,
// leaving a stranger's own children -- never this attempt's -- as the
// only thing left at that exact number; no PID or PGID recheck, however
// close to a signal, can tell that apart from the harmless case where
// nothing was reused. So recovery must refuse to guess: report
// ReconcileRequired and send zero signals, leaving this real, live
// descendant genuinely untouched -- proof no signal reached anything,
// not a fake unrelated process standing in for one.
func TestRecoverManagedAttempt_DeadLeaderLiveDescendantIsReconcileRequiredWithoutSignal(t *testing.T) {
	leader, descendantPID := leaderExitsLeavingDescendant(t)
	if IsAlive(leader.PID) {
		t.Fatal("test setup: leader did not exit")
	}
	if !IsAlive(descendantPID) {
		t.Fatal("test setup: descendant did not survive its leader")
	}

	dir := t.TempDir()
	beginManagedRecord(t, dir, deadManagedRecoveryProcess(t), leader)

	decision, err := RecoverManagedAttempt(context.Background(), dir)
	if decision != ReconcileRequired {
		t.Fatalf("decision = %v, want ReconcileRequired", decision)
	}
	if !errors.Is(err, ownership.ErrReconciliationRequired) {
		t.Fatalf("err = %v, want ownership.ErrReconciliationRequired", err)
	}
	if !IsAlive(descendantPID) {
		t.Fatal("descendant was signalled with no stable authority over its group")
	}
}

// TestRecoverManagedAttempt_LiveHelperDeadLeaderLiveDescendantIsReconcileRequiredWithoutSignal
// is restart called into the exact window between an agent leader's own
// crash and its still-live, real dedicated helper's own cleanup of it --
// leader already dead, its descendant still alive, cleanup not yet
// started -- constructed deterministically (leaderExitsLeavingDescendant's
// own "exit 0" already fully reaped the leader before this ever runs, no
// race against a background cleanup to win) rather than raced against a
// real helper's own unpredictable timing. The live-helper gate must still
// fire first, before this package's own group check is ever reached, and
// send nothing to the leader's own surviving descendant either.
func TestRecoverManagedAttempt_LiveHelperDeadLeaderLiveDescendantIsReconcileRequiredWithoutSignal(t *testing.T) {
	leader, descendantPID := leaderExitsLeavingDescendant(t)
	dir := t.TempDir()
	beginManagedRecord(t, dir, liveManagedRecoveryProcess(t), leader)

	decision, err := RecoverManagedAttempt(context.Background(), dir)
	if decision != ReconcileRequired || !errors.Is(err, ErrLiveHelper) || !IsAlive(descendantPID) {
		t.Fatalf("decision=%v err=%v descendantAlive=%v, want ReconcileRequired/ErrLiveHelper/true", decision, err, IsAlive(descendantPID))
	}
}
