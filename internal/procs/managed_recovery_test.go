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

// TestRecoverManagedAttempt_DeadHelperLiveAgentStopsSurvivorFirst is
// Factory #100's "verified cleanup before replay" guarantee at the
// procs layer: a survivor independently confirmed alive by PID and
// start time is stopped before ReplaySafe is ever returned.
func TestRecoverManagedAttempt_DeadHelperLiveAgentStopsSurvivorFirst(t *testing.T) {
	dir := t.TempDir()
	survivor := liveManagedRecoveryProcess(t)
	beginManagedRecord(t, dir, deadManagedRecoveryProcess(t), survivor)

	decision, err := RecoverManagedAttempt(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if decision != ReplaySafe {
		t.Fatalf("decision = %v, want ReplaySafe", decision)
	}
	if IsAlive(survivor.PID) {
		t.Fatal("verified survivor was not stopped")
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

// TestRecoverManagedAttempt_DeadLeaderLiveDescendantStopsGroupFirst is
// Factory #100's "stop verified survivors before replay" guarantee for
// the shape an agent's own crash, not just its helper's, leaves behind:
// the recorded leader PID is independently confirmed gone, but a
// descendant it spawned is still alive in its own group. Checking only
// whether the leader's own PID is still alive (FindStale) would wrongly
// call this ReplaySafe with the descendant still running; groupIsEmpty
// is the check that catches it.
func TestRecoverManagedAttempt_DeadLeaderLiveDescendantStopsGroupFirst(t *testing.T) {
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
	if err != nil {
		t.Fatal(err)
	}
	if decision != ReplaySafe {
		t.Fatalf("decision = %v, want ReplaySafe", decision)
	}
	if IsAlive(descendantPID) {
		t.Fatal("descendant orphaned by its dead leader survived recovery")
	}
}

// TestRecoverManagedAttempt_ReusedLeaderPID is Factory #100's PID/PGID-
// reuse guard: once a dead leader's PID is reused by a live process
// (faked via DefaultLookup -- a real PID wraparound isn't provocable
// deterministically, and this must never touch an unrelated real one),
// bare liveness can't tell a new same-numbered group leader (unsafe,
// refuse) from an unrelated member of some other group (not a target the
// signal below would reach, so the real descendant still gets cleaned up).
func TestRecoverManagedAttempt_ReusedLeaderPID(t *testing.T) {
	for _, tc := range []struct {
		name    string
		sameGrp bool
		want    RecoveryDecision
	}{
		{"same group leader: refused", true, ReconcileRequired},
		{"different group: still replays", false, ReplaySafe},
	} {
		t.Run(tc.name, func(t *testing.T) {
			leader, descendantPID := leaderExitsLeavingDescendant(t)
			if IsAlive(leader.PID) {
				t.Fatal("test setup: leader did not exit")
			}
			if !IsAlive(descendantPID) {
				t.Fatal("test setup: descendant did not survive its leader")
			}
			dir := t.TempDir()
			beginManagedRecord(t, dir, deadManagedRecoveryProcess(t), leader)

			original := DefaultLookup
			DefaultLookup = func(pid int) (Identity, error) {
				if pid != leader.PID {
					return original(pid)
				}
				group := pid + 1
				if tc.sameGrp {
					group = pid
				}
				return Identity{PID: pid, StartTime: leader.StartTime + 1, GroupID: group}, nil
			}
			t.Cleanup(func() { DefaultLookup = original })

			decision, err := RecoverManagedAttempt(context.Background(), dir)
			if decision != tc.want {
				t.Fatalf("decision = %v, want %v", decision, tc.want)
			}
			if tc.want == ReconcileRequired {
				if err == nil {
					t.Fatal("want an error when the recorded leader's pid appears reused as a same-numbered leader")
				}
				if !IsAlive(descendantPID) {
					t.Fatal("descendant was signalled despite uncertain ownership of its group")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if IsAlive(descendantPID) {
					t.Fatal("descendant orphaned by its dead leader survived recovery")
				}
			}
		})
	}
}
