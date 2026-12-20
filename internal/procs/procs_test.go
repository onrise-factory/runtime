package procs

import (
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestStart_ReturnsIdentityWithPIDAndGroupIDEqual(t *testing.T) {
	cmd := exec.Command("sleep", "5") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	h, err := Start(cmd)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	ensureHandleCleanup(t, h)

	id := h.Identity()
	if id.PID <= 0 {
		t.Fatalf("Identity.PID = %d, want positive", id.PID)
	}
	if id.GroupID != id.PID {
		t.Fatalf("Identity.GroupID = %d, want %d (equal to PID)", id.GroupID, id.PID)
	}

	if err := h.Stop(context.Background(), StopOptions{Grace: 200 * time.Millisecond}); err != nil {
		t.Errorf("Stop: %v", err)
	}
}

func TestStart_SucceedsForImmediatelyExitingCommand(t *testing.T) {
	// "true" exits essentially instantly, so across enough iterations
	// readStartTime(pid) is very likely to run after the kernel has
	// already turned the process into a zombie (exited, not yet reaped
	// by this same Start call). Start must still succeed and hand back a
	// working handle: the zombie policy belongs to the liveness lookup
	// FindStale/StopIdentity use, not to the reader Start itself uses.
	for i := range 200 {
		cmd := exec.Command("true") //nolint:gosec // test-only: fixed args, no attacker-controlled input
		h, err := Start(cmd)
		if err != nil {
			t.Fatalf("iteration %d: Start: %v", i, err)
		}
		if h == nil {
			t.Fatalf("iteration %d: Start returned a nil handle with a nil error", i)
		}
		if _, err := h.Wait(); err != nil {
			t.Fatalf("iteration %d: Wait: %v", i, err)
		}
	}
}

func TestStart_ReadStartTimeFails_KillsAndReapsBeforeReturning(t *testing.T) {
	orig := readStartTime
	t.Cleanup(func() { readStartTime = orig })

	boom := errors.New("boom")
	readStartTime = func(int) (int64, error) { return 0, boom }

	cmd := helperCommand("sleep-ignore-term")
	h, err := Start(cmd)
	if h != nil {
		t.Errorf("Start returned a non-nil handle on readStartTime failure")
	}
	if !errors.Is(err, boom) {
		t.Fatalf("Start err = %v, want %v", err, boom)
	}

	// Start() launched the process before the injected readStartTime
	// failure; it must not be left running just because Start reported an
	// error.
	deadline := time.Now().Add(5 * time.Second)
	for !processGone(cmd.Process.Pid) {
		if time.Now().After(deadline) {
			t.Fatalf("process %d still alive after Start failed", cmd.Process.Pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestStop_SendsSIGTERMThenSIGKILLAfterGrace_ReturnsWhenGroupEmpty(t *testing.T) {
	h, _ := startReadyHelper(t, "sleep-ignore-term")
	ensureHandleCleanup(t, h)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	grace := 200 * time.Millisecond
	start := time.Now()
	if err := h.Stop(ctx, StopOptions{Grace: grace}); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	elapsed := time.Since(start)

	if elapsed < grace {
		t.Errorf("Stop returned after %s, want >= grace (%s) since SIGTERM is ignored", elapsed, grace)
	}
	if !processGone(h.Identity().PID) {
		t.Errorf("process %d still alive after Stop returned", h.Identity().PID)
	}
}

func TestStop_GrandchildIgnoringTerm_KilledBySIGKILL_WithinGracePlusTwoSeconds(t *testing.T) {
	// AC4 names a group member that ignores SIGTERM and is not the
	// directly-tracked process -- the nested "spawn-grandchild" scenario
	// (already covered for correctness, with no timing assertion, by
	// TestStop_ChildWithGrandchild_NoSurvivors) is one instance of that,
	// but it makes this specific test flaky under load for a reason that
	// has nothing to do with Stop's own speed: once "spawn-grandchild"'s
	// own process dies from SIGTERM, its still-ignoring child is orphaned
	// and reparented to whatever ancestor happens to be above this test
	// binary in the process tree. Stop only returns once that descendant
	// is fully reaped (groupIsEmpty polls kill(-pgid, 0) for ESRCH), and
	// on a busy host that ancestor can take seconds to get around to
	// reaping an adopted zombie it has no other reason to care about.
	// Starting the ignoring process directly from this test, in the same
	// group, means the test itself is always its real parent and reaps it
	// the instant it exits, so the measured elapsed time reflects only
	// what Stop is actually responsible for.
	h, _ := startReadyHelper(t, "sleep-ignore-term")
	ensureHandleCleanup(t, h)

	descendant, descendantDone := startReadyDescendantInGroup(t, "sleep-ignore-term", h.Identity().GroupID)
	t.Cleanup(func() {
		_ = syscall.Kill(descendant.Process.Pid, syscall.SIGKILL)
		<-descendantDone
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	grace := 200 * time.Millisecond
	start := time.Now()
	if err := h.Stop(ctx, StopOptions{Grace: grace}); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	elapsed := time.Since(start)

	bound := grace + 2*time.Second
	if elapsed > bound {
		t.Errorf("Stop took %s, want <= %s (grace + 2s)", elapsed, bound)
	}
	if !processGone(h.Identity().PID) {
		t.Errorf("child %d still alive after Stop", h.Identity().PID)
	}
	select {
	case <-descendantDone:
	default:
		t.Errorf("descendant %d still alive after Stop", descendant.Process.Pid)
	}
}

func TestStop_ContextCanceledBeforeGraceElapses_StillKillsAndReaps(t *testing.T) {
	h, _ := startReadyHelper(t, "sleep-ignore-term")
	ensureHandleCleanup(t, h)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	// Grace is intentionally much longer than the context's own deadline,
	// so stopGroup is still waiting out the SIGTERM grace period when ctx
	// expires.
	err := h.Stop(ctx, StopOptions{Grace: 5 * time.Second})
	if err == nil {
		t.Fatalf("Stop: want a context error, got nil")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Stop err = %v, want context.DeadlineExceeded", err)
	}

	// Despite returning a context error, Stop must not leave the process
	// (or the reaper goroutine waiting on it) running.
	deadline := time.Now().Add(5 * time.Second)
	for !processGone(h.Identity().PID) {
		if time.Now().After(deadline) {
			t.Fatalf("process %d still alive 5s after Stop returned on context cancellation", h.Identity().PID)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestStop_ChildWithGrandchild_NoSurvivors(t *testing.T) {
	h, line := startReadyHelper(t, "spawn-grandchild")
	ensureHandleCleanup(t, h)
	grandchildPID := parseDescendantPID(t, line)
	t.Cleanup(func() { killAndReap(t, grandchildPID) })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := h.Stop(ctx, StopOptions{Grace: 200 * time.Millisecond}); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	if !processGone(h.Identity().PID) {
		t.Errorf("child %d still alive after Stop", h.Identity().PID)
	}
	if !processGone(grandchildPID) {
		t.Errorf("grandchild %d still alive after Stop", grandchildPID)
	}
}

func TestStop_SetsidDescendant_SurvivesAsDocumentedLimitation(t *testing.T) {
	h, line := startReadyHelper(t, "setsid-detach")
	ensureHandleCleanup(t, h)
	detachedPID := parseDescendantPID(t, line)
	t.Cleanup(func() { killAndReap(t, detachedPID) })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := h.Stop(ctx, StopOptions{Grace: 200 * time.Millisecond}); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	if !processGone(h.Identity().PID) {
		t.Errorf("child %d still alive after Stop", h.Identity().PID)
	}
	if processGone(detachedPID) {
		t.Errorf("setsid descendant %d is gone; this is a pinned, documented limitation: it is expected to survive Stop", detachedPID)
	}
}

// parseDescendantPID parses the "ready <pid>" line written by a helper mode
// that spawns a descendant and reports its PID.
func parseDescendantPID(t *testing.T, line string) int {
	t.Helper()
	fields := strings.Fields(line)
	if len(fields) != 2 {
		t.Fatalf("ready line = %q, want \"ready <pid>\"", line)
	}
	pid, err := strconv.Atoi(fields[1])
	if err != nil {
		t.Fatalf("parsing descendant PID from %q: %v", line, err)
	}
	return pid
}

// killAndReap directly kills a process this package's own API was never
// asked to manage, so a test that intentionally leaves one behind (the
// setsid limitation) does not leak it past the test run.
func killAndReap(t *testing.T, pid int) {
	t.Helper()
	_ = syscall.Kill(pid, syscall.SIGKILL)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if processGone(pid) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("process %d still alive after SIGKILL and 5s wait", pid)
}

// ensureHandleCleanup registers a safety-net cleanup for h, independent of
// whatever the test's own Stop/StopIdentity call does, so a test that
// fails or panics before or during its own cleanup never leaks a process
// into the rest of the run. It force-kills the group and reaps the
// directly-started process via h.Wait (safe to call whether or not Stop
// already ran): a zombie still answers kill(-pgid, 0) successfully, so
// killing without reaping would not actually free the process.
func ensureHandleCleanup(t *testing.T, h *Handle) {
	t.Helper()
	t.Cleanup(func() {
		_ = syscall.Kill(-h.Identity().GroupID, syscall.SIGKILL)
		_, _ = h.Wait()
	})
}

func processGone(pid int) bool {
	err := syscall.Kill(pid, 0)
	return errors.Is(err, syscall.ESRCH)
}
