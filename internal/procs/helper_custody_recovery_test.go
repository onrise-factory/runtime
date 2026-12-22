//go:build linux || darwin

package procs

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/ownership"
)

// TestRecoverManagedAttempt_LiveHelperCustodyProvesCleanupBeforeReplay is
// Factory #100's positive leader-exit case, end to end, through the real
// dedicated launch parent this package already runs (lifecycle.go), not
// a faked record: that parent is the agent's own OS parent, so its
// observation of the agent's exit (ObserveChildExit, a kernel wait4 tied
// to this exact child it forked) and the group it itself created via
// Setpgid are never subject to the PID/PGID reuse risk a restarting
// process's own recheck can never close (see managed_recovery.go's
// errDeadLeaderGroup). That is the one stable authority this package
// has for an agent leader's own crash -- retained from launch,
// independent of whether the leader itself stays alive, and never
// assuming any handle of this test's own, or a restarting process's,
// survives the leader's exit: every assertion below after the kill
// reads only RecoverManagedAttempt's and the durable record's own view.
//
// While the helper is alive and has not yet acted, a restart must find
// this unproven and send nothing -- the "unproven case". Only once the
// helper's own cleanup has independently confirmed the group empty and
// durably recorded Complete, proven here by the real descendant already
// being dead *before* RecoverManagedAttempt is called again, does
// restart see ReplaySafe.
func TestRecoverManagedAttempt_LiveHelperCustodyProvesCleanupBeforeReplay(t *testing.T) {
	becomeSubreaperForTest(t)
	dir, permit := fencedAttempt(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	h, err := LaunchFenced(ctx, helperCommand("waitability-child-fast"), helperCommand("spawn-grandchild"), dir, permit)
	if err != nil {
		t.Fatalf("LaunchFenced: %v", err)
	}
	defer h.Close()
	t.Cleanup(func() { stopLaunchForTest(h) })
	if _, err := h.ResolveStartup(ctx); err != nil {
		t.Fatalf("ResolveStartup: %v", err)
	}

	line, err := bufio.NewReader(h.Stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("reading descendant readiness: %v", err)
	}
	fields := strings.Fields(line)
	if len(fields) != 2 || fields[0] != "ready" {
		t.Fatalf("unexpected readiness line %q", line)
	}
	descendantPID, err := strconv.Atoi(fields[1])
	if err != nil {
		t.Fatalf("parsing descendant pid: %v", err)
	}
	if !IsAlive(h.PID()) || !IsAlive(descendantPID) {
		t.Fatal("test setup: leader or descendant is not alive")
	}
	helperPID := readHelperPID(t, dir)

	// Unproven case: the helper and its agent leader are both still
	// alive and the helper has done nothing yet. A restart must defer
	// entirely to the live helper's own eventual cleanup.
	decision, recoverErr := RecoverManagedAttempt(ctx, dir)
	if decision != ReconcileRequired {
		t.Fatalf("unproven case: decision = %v, want ReconcileRequired", decision)
	}
	if !errors.Is(recoverErr, ErrLiveHelper) {
		t.Fatalf("unproven case: err = %v, want ErrLiveHelper", recoverErr)
	}
	if !IsAlive(h.PID()) || !IsAlive(descendantPID) {
		t.Fatal("unproven case: a process was signalled while the helper still holds custody")
	}

	// The agent leader crashes. The descendant, in the same group but a
	// separate process, is deliberately left untouched by this kill.
	if err := syscall.Kill(h.PID(), syscall.SIGKILL); err != nil {
		t.Fatalf("killing agent leader: %v", err)
	}

	// The still-live helper is the sole waiter for its own direct
	// child: its own observation of this exact exit, not any recheck of
	// ours, is what authorizes it to clean up the group next.
	outcome := h.Run(ctx, nil)
	if outcome.CleanupErr != nil {
		t.Fatalf("helper custody cleanup: %+v", outcome)
	}
	if IsAlive(descendantPID) {
		t.Fatal("descendant survived its leader's crash despite verified helper cleanup")
	}
	// h.Run returns once the helper's final reply is sent, which races
	// the OS actually finishing that now-exiting process's own reaping;
	// a real restart would never run microseconds after a crash, so
	// wait for that here instead of asserting against a transient gap.
	waitForProcessGone(t, helperPID)
	// IsAlive above already tolerates an unreaped zombie, but
	// groupIsEmpty's own raw kill(-pgid, 0) check -- the one
	// RecoverManagedAttempt actually uses -- does not: a genuinely dead
	// descendant still answers that probe until something reaps it.
	// becomeSubreaperForTest made this process the descendant's parent
	// once the agent died, so this blocks for a real, deterministic
	// reap, never a timing guess.
	reapDescendant(t, descendantPID)

	decision, err = RecoverManagedAttempt(ctx, dir)
	if err != nil {
		t.Fatalf("RecoverManagedAttempt after verified cleanup: %v", err)
	}
	if decision != ReplaySafe {
		t.Fatalf("decision = %v, want ReplaySafe", decision)
	}

	lock, err := ownership.Acquire(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	record, err := lock.Read()
	_ = lock.Close()
	if err != nil || record.Phase != ownership.Complete || record.AgentPID != h.PID() {
		t.Fatalf("durable evidence: %+v %v", record, err)
	}
}

// tamperRecordPhase directly overwrites dir's ownership record with
// phase, bypassing every legitimate write path (Begin/Running/Complete)
// entirely: Factory #100's own Gate 2 decision is that a writable
// record alone can never prove cleanup, and a writer's own correctness
// cannot protect the record's integrity after a restart reads it back,
// so these tests simulate a stale or corrupted claim directly rather
// than trusting any in-package writer to produce one.
func tamperRecordPhase(t *testing.T, dir string, record ownership.Record, phase string) {
	t.Helper()
	record.Phase = phase
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "ownership.json"), data, 0o600); err != nil { //nolint:gosec // test-owned record under t.TempDir
		t.Fatal(err)
	}
}

// TestRecoverManagedAttempt_TamperedCompleteWhileHelperAliveIsReconcileRequiredWithoutSignal
// proves Factory #100's Gate 2 constraint directly: Phase is forced to
// Complete by a raw file write, bypassing completeOwnership entirely,
// while the helper is genuinely still alive and has done nothing. The
// live-helper check must still catch it and send nothing to either
// process, regardless of what the tampered Phase claims.
func TestRecoverManagedAttempt_TamperedCompleteWhileHelperAliveIsReconcileRequiredWithoutSignal(t *testing.T) {
	dir := t.TempDir()
	helper, agent := liveManagedRecoveryProcess(t), liveManagedRecoveryProcess(t)
	beginManagedRecord(t, dir, helper, agent)
	tamperRecordPhase(t, dir, ownership.Record{Attempt: filepath.Base(dir), Generation: 1, Nonce: "n", HelperPID: helper.PID, HelperStart: helper.StartTime, AgentPID: agent.PID, AgentStart: agent.StartTime}, ownership.Complete)

	decision, err := RecoverManagedAttempt(context.Background(), dir)
	if decision != ReconcileRequired {
		t.Fatalf("decision = %v, want ReconcileRequired", decision)
	}
	if !errors.Is(err, ErrLiveHelper) {
		t.Fatalf("err = %v, want ErrLiveHelper", err)
	}
	if !IsAlive(helper.PID) || !IsAlive(agent.PID) {
		t.Fatal("a process was signalled based on a tampered Complete record")
	}
}

// TestRecoverManagedAttempt_TamperedCompleteWhileSurvivorAliveStopsSurvivorFirst
// proves the same constraint once the helper is dead: a tampered
// Complete claim must not let a genuinely live survivor through
// unstopped. Independent re-verification, never the record's own
// Phase, is what finds it and stops it before ReplaySafe.
func TestRecoverManagedAttempt_TamperedCompleteWhileSurvivorAliveIsReconcileRequiredWithoutSignal(t *testing.T) {
	dir := t.TempDir()
	survivor := liveManagedRecoveryProcess(t)
	helper := deadManagedRecoveryProcess(t)
	beginManagedRecord(t, dir, helper, survivor)
	tamperRecordPhase(t, dir, ownership.Record{Attempt: filepath.Base(dir), Generation: 1, Nonce: "n", HelperPID: helper.PID, HelperStart: helper.StartTime, AgentPID: survivor.PID, AgentStart: survivor.StartTime}, ownership.Complete)

	decision, err := RecoverManagedAttempt(context.Background(), dir)
	if decision != ReconcileRequired || !errors.Is(err, ErrLiveHelper) || !IsAlive(survivor.PID) {
		t.Fatalf("decision=%v err=%v survivorAlive=%v, want ReconcileRequired/ErrLiveHelper/true", decision, err, IsAlive(survivor.PID))
	}
}

// TestRecoverManagedAttempt_MissingReplyNeverRecordedAgentIsReconcileRequired
// is Factory #100 Gate 2's "loss of the helper reply" case: the launch
// committed (Phase advanced past Reserved to Launching) but the reply
// that would have carried the agent's own PID never arrived, so
// AgentPID is still 0. Nothing here identifies what, if anything, to
// even look for, so recovery must reconcile rather than assume the
// missing reply meant a clean exit.
func TestRecoverManagedAttempt_MissingReplyNeverRecordedAgentIsReconcileRequired(t *testing.T) {
	dir := t.TempDir()
	helper := deadManagedRecoveryProcess(t)
	lock, err := ownership.Acquire(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	r := ownership.Record{Attempt: filepath.Base(dir), Generation: 1, Nonce: "n", HelperPID: helper.PID, HelperStart: helper.StartTime}
	beginErr := lock.Begin(r)
	_ = lock.Close()
	if beginErr != nil {
		t.Fatal(beginErr)
	}

	decision, err := RecoverManagedAttempt(context.Background(), dir)
	if decision != ReconcileRequired {
		t.Fatalf("decision = %v, want ReconcileRequired", decision)
	}
	if err == nil {
		t.Fatal("want an error when the agent was never recorded")
	}
}

// readHelperPID reads dir's current ownership record and returns its
// HelperPID, for a caller that needs to independently confirm that
// exact OS process -- not the agent's -- is later fully gone.
func readHelperPID(t *testing.T, dir string) int {
	t.Helper()
	lock, err := ownership.Acquire(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	record, err := lock.Read()
	if err != nil {
		t.Fatal(err)
	}
	return record.HelperPID
}

// waitForProcessGone polls DefaultLookup until pid is independently
// confirmed gone, bounded by a deadline: the launch parent's final
// reply over the status pipe races its own process actually finishing
// exit, and this closes that gap deterministically instead of relying
// on timing.
func waitForProcessGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := DefaultLookup(pid); errors.Is(err, ErrProcessNotFound) {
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
func stopLaunchForTest(h *LaunchHandle) {
	stopCtx, cancel := context.WithCancel(context.Background())
	cancel()
	h.Run(stopCtx, nil)
	h.Close()
}
