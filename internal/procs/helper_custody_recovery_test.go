//go:build linux || darwin

package procs

import (
	"bufio"
	"context"
	"errors"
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
	dir, permit := fencedAttempt(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	h, err := LaunchFenced(ctx, helperCommand("waitability-child-fast"), helperCommand("spawn-grandchild"), dir, permit)
	if err != nil {
		t.Fatalf("LaunchFenced: %v", err)
	}
	defer h.Close()
	t.Cleanup(func() { _ = syscall.Kill(-h.PID(), syscall.SIGKILL) })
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
