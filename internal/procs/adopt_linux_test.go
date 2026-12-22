//go:build linux

package procs

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"
)

// TestChildrenOf_FindsRealLiveChild proves childrenOf's /proc scan finds
// an actual, still-running direct child of this test process by pid,
// and does not report an unrelated pid (its own parent) as one.
func TestChildrenOf_FindsRealLiveChild(t *testing.T) {
	cmd := helperCommand("sleep-ignore-term")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}()
	buf := make([]byte, 6)
	if _, err := stdout.Read(buf); err != nil {
		t.Fatalf("waiting for helper ready signal: %v", err)
	}

	children, err := childrenOf(os.Getpid())
	if err != nil {
		t.Fatalf("childrenOf: %v", err)
	}
	found := false
	for _, pid := range children {
		if pid == cmd.Process.Pid {
			found = true
		}
		if pid == os.Getppid() {
			t.Errorf("childrenOf reported this process's own parent (%d) as its child", pid)
		}
	}
	if !found {
		t.Errorf("childrenOf(%d) = %v, want it to include the real child %d", os.Getpid(), children, cmd.Process.Pid)
	}
}

// TestKillAndReapOwnedChild_NotOurChild_NeverSignals proves the kernel-
// verified ownership check, not childrenOf's /proc listing, is what
// decides whether a candidate is ever signalled: PID 1 is a real, live,
// unrelated process -- never this test process's child -- so
// killAndReapOwnedChild must leave it alone (P_PIDFD waitid fails
// ECHILD) and report success (nothing of ours to clean up here),
// without sending it any signal. This is the "unrelated target"
// coverage the real reparenting scenario below cannot itself exercise,
// since everything it touches really is this process's own descendant.
func TestKillAndReapOwnedChild_NotOurChild_NeverSignals(t *testing.T) {
	if os.Getpid() == 1 {
		t.Skip("this test process is itself pid 1; the premise (an unrelated, un-ownable pid) does not hold")
	}
	if _, err := os.Stat("/proc/1"); err != nil {
		t.Skipf("pid 1 is not inspectable here: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := killAndReapOwnedChild(ctx, 1); err != nil {
		t.Fatalf("killAndReapOwnedChild(1) = %v, want nil (not our child, so never an error)", err)
	}

	// Independent evidence, outside any of this package's own scanning
	// helpers: pid 1 must still be a real, live process, proving no
	// signal ever reached it.
	if _, err := os.Stat("/proc/1"); err != nil {
		t.Fatalf("pid 1 no longer inspectable after killAndReapOwnedChild: %v", err)
	}
}

// TestKillAndReapOwnedChild_AlreadyGone_ReturnsNil proves a pid that no
// longer exists at all (pidfd_open itself fails ESRCH) is treated as
// already cleaned up, not as an error.
func TestKillAndReapOwnedChild_AlreadyGone_ReturnsNil(t *testing.T) {
	cmd := exec.Command("true") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	pid := cmd.Process.Pid
	if err := cmd.Wait(); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !processGone(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("pid %d never became fully gone", pid)
		}
		time.Sleep(5 * time.Millisecond)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := killAndReapOwnedChild(ctx, pid); err != nil {
		t.Fatalf("killAndReapOwnedChild(%d) = %v, want nil for an already-gone pid", pid, err)
	}
}

// TestReapAdoptedDescendants_NoAdoptedChildren_ReturnsNilPromptly proves
// the common case -- this test process has nothing reparented to it --
// completes without blocking for ctx's own deadline.
func TestReapAdoptedDescendants_NoAdoptedChildren_ReturnsNilPromptly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	if err := reapAdoptedDescendants(ctx); err != nil {
		t.Fatalf("reapAdoptedDescendants: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("reapAdoptedDescendants took %s with nothing to adopt, want well under ctx's 5s deadline", elapsed)
	}
}

// TestReapAdoptedDescendants_ContextAlreadyDone_ReportsCleanupUncertain
// proves a ctx that is already done is itself surfaced as
// ErrCleanupUncertain, via the explicit check at the top of the scan
// loop, never silently treated as success just because no descendant
// happened to need cleaning up on this particular run.
func TestReapAdoptedDescendants_ContextAlreadyDone_ReportsCleanupUncertain(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := reapAdoptedDescendants(ctx); !errors.Is(err, ErrCleanupUncertain) {
		t.Fatalf("reapAdoptedDescendants = %v, want ErrCleanupUncertain", err)
	}
}
