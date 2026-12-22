//go:build linux

package procs

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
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

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	children, err := childrenOf(ctx, os.Getpid())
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

// TestChildrenOf_ContextDoneDuringScan_ReturnsContextError proves the
// /proc scan itself is bounded by ctx, checked on every entry, not only
// once before or after the whole scan: with a real child present (so
// the loop body actually runs) and ctx already done, childrenOf must
// still report the context error rather than complete the scan and
// return whatever it found.
func TestChildrenOf_ContextDoneDuringScan_ReturnsContextError(t *testing.T) {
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

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := childrenOf(ctx, os.Getpid()); !errors.Is(err, context.Canceled) {
		t.Fatalf("childrenOf = %v, want context.Canceled", err)
	}
}

// TestReapAdoptedDescendants_ContextExpiresDuringScan_NeverReportsSuccess
// proves that a ctx deadline which expires during (or immediately after)
// an otherwise-legitimate, genuinely empty childrenOf scan is never
// silently accepted as a clean success: the scan's own result, however
// clean, is only trustworthy if gathered within ctx's bound.
func TestReapAdoptedDescendants_ContextExpiresDuringScan_NeverReportsSuccess(t *testing.T) {
	orig := childrenOfFn
	childrenOfFn = func(ctx context.Context, parent int) ([]int, error) {
		children, err := orig(ctx, parent)
		time.Sleep(300 * time.Millisecond)
		return children, err
	}
	defer func() { childrenOfFn = orig }()

	// 50ms is ample margin above any plausible setup/scheduling jitter
	// for the ctx.Err() check at the very top of the loop (before
	// childrenOfFn is even called) to still see time left, while
	// childrenOfFn's own 300ms delay guarantees ctx is expired by the
	// time it returns -- isolating the check this test targets (right
	// after childrenOfFn, before trusting its result) from the
	// pre-existing top-of-loop one.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := reapAdoptedDescendants(ctx); !errors.Is(err, ErrCleanupUncertain) {
		t.Fatalf("reapAdoptedDescendants = %v, want ErrCleanupUncertain (ctx expired during the scan, even though the scan itself found nothing)", err)
	}
}

// TestReapAdoptedDescendants_ProcScanMissesRealChild_FailsClosedViaKernelCheck
// proves verifyNoChildrenRemainKernel's independent, /proc-free check is
// what actually decides "clean", not childrenOf's /proc listing alone:
// childrenOfFn is overridden to simulate a /proc view that misses a real,
// live child entirely -- standing in for a remount or pid-namespace
// mismatch, with no real mount ever touched, per the no-host-remounts
// constraint -- and reapAdoptedDescendants must still fail closed rather
// than trust that false "clean" report. It also proves the real child is
// never touched in this scenario: the independent check only detects the
// mismatch, it does not itself enumerate or signal anything.
func TestReapAdoptedDescendants_ProcScanMissesRealChild_FailsClosedViaKernelCheck(t *testing.T) {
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

	orig := childrenOfFn
	childrenOfFn = func(ctx context.Context, parent int) ([]int, error) {
		return nil, nil
	}
	defer func() { childrenOfFn = orig }()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := reapAdoptedDescendants(ctx); !errors.Is(err, ErrCleanupUncertain) {
		t.Fatalf("reapAdoptedDescendants = %v, want ErrCleanupUncertain: the independent kernel check must catch a /proc scan that missed a real child", err)
	}

	if err := syscall.Kill(cmd.Process.Pid, 0); err != nil {
		t.Fatalf("child %d no longer alive after the false-clean scan: %v", cmd.Process.Pid, err)
	}
}

// TestVerifyNoChildrenRemainKernel_ContextExpiresDuringCheck_FailsClosed
// deterministically reproduces ctx expiring during the final kernel
// check itself, with no sleep and no timing race: waitidNoChildrenFn is
// overridden to cancel ctx itself, synchronously, immediately before
// returning a hard-coded unix.ECHILD -- so ctx is guaranteed done by
// the time verifyNoChildrenRemainKernel inspects it, every run, on any
// host. A genuine ECHILD is not, by itself, enough: it only proves the
// kernel had none at the instant the syscall ran, not that this
// happened within ctx's bound, so verifyNoChildrenRemainKernel must
// still fail closed as ErrCleanupUncertain rather than accept that
// ECHILD as success just because the check itself succeeded.
//
// Because ErrCleanupUncertain also wraps this function's two other
// failure branches (a real remaining child, or any other waitid
// error), asserting it alone would equally pass if the override's
// ECHILD were mishandled some other way, or never actually reached the
// expired-ctx branch at all. called and sawCtxDone make the override's
// own execution and the expired state it fed the production code both
// explicit, not just inferred from the final error.
func TestVerifyNoChildrenRemainKernel_ContextExpiresDuringCheck_FailsClosed(t *testing.T) {
	orig := waitidNoChildrenFn
	var called bool
	var sawCtxDone bool
	ctx, cancel := context.WithCancel(context.Background())
	waitidNoChildrenFn = func() error {
		called = true
		cancel()
		sawCtxDone = ctx.Err() != nil
		return unix.ECHILD
	}
	defer func() {
		waitidNoChildrenFn = orig
		cancel()
	}()

	err := verifyNoChildrenRemainKernel(ctx)
	if !called {
		t.Fatalf("waitidNoChildrenFn was never called; this test exercises nothing")
	}
	if !sawCtxDone {
		t.Fatalf("ctx was not yet done when the override ran; this test did not reach the intended expired-ctx state")
	}
	if !errors.Is(err, ErrCleanupUncertain) {
		t.Fatalf("verifyNoChildrenRemainKernel = %v, want ErrCleanupUncertain (ctx expired during the kernel check, even though waitid itself reported ECHILD)", err)
	}
	if !strings.Contains(err.Error(), "not within ctx's deadline") {
		t.Fatalf("verifyNoChildrenRemainKernel = %v, want it to specifically report the expired-ctx-after-ECHILD case, not one of this function's other two failure branches", err)
	}
}

// TestVerifyNoChildrenRemainKernel_ECHILDWithinDeadline_ReturnsNilControl
// is the positive control for the test above: the same hard-coded
// unix.ECHILD, but with ctx left unexpired, must still return nil. This
// proves the expired-ctx test's failure is specific to ctx actually
// being done, not a standing false pass where the function fails
// closed unconditionally regardless of ctx's state.
func TestVerifyNoChildrenRemainKernel_ECHILDWithinDeadline_ReturnsNilControl(t *testing.T) {
	orig := waitidNoChildrenFn
	var called bool
	waitidNoChildrenFn = func() error {
		called = true
		return unix.ECHILD
	}
	defer func() { waitidNoChildrenFn = orig }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := verifyNoChildrenRemainKernel(ctx)
	if !called {
		t.Fatalf("waitidNoChildrenFn was never called; this test exercises nothing")
	}
	if err != nil {
		t.Fatalf("verifyNoChildrenRemainKernel = %v, want nil (a genuine ECHILD within an unexpired ctx is a clean success)", err)
	}
}
