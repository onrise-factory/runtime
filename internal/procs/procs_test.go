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
	defer stopHandle(t, h)

	if h.identity.PID <= 0 {
		t.Fatalf("Identity.PID = %d, want positive", h.identity.PID)
	}
	if h.identity.GroupID != h.identity.PID {
		t.Fatalf("Identity.GroupID = %d, want %d (equal to PID)", h.identity.GroupID, h.identity.PID)
	}
}

func TestStop_SendsSIGTERMThenSIGKILLAfterGrace_ReturnsWhenGroupEmpty(t *testing.T) {
	h, _ := startReadyHelper(t, "sleep-ignore-term")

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
	if !processGone(h.identity.PID) {
		t.Errorf("process %d still alive after Stop returned", h.identity.PID)
	}
}

func TestStop_GrandchildIgnoringTerm_KilledBySIGKILL_WithinGracePlusTwoSeconds(t *testing.T) {
	h, _ := startReadyHelper(t, "sleep-ignore-term")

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
}

func TestStop_ChildWithGrandchild_NoSurvivors(t *testing.T) {
	h, line := startReadyHelper(t, "spawn-grandchild")
	grandchildPID := parseDescendantPID(t, line)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := h.Stop(ctx, StopOptions{Grace: 200 * time.Millisecond}); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	if !processGone(h.identity.PID) {
		t.Errorf("child %d still alive after Stop", h.identity.PID)
	}
	if !processGone(grandchildPID) {
		t.Errorf("grandchild %d still alive after Stop", grandchildPID)
	}
}

func TestStop_SetsidDescendant_SurvivesAsDocumentedLimitation(t *testing.T) {
	h, line := startReadyHelper(t, "setsid-detach")
	detachedPID := parseDescendantPID(t, line)
	t.Cleanup(func() { killAndReap(t, detachedPID) })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := h.Stop(ctx, StopOptions{Grace: 200 * time.Millisecond}); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	if !processGone(h.identity.PID) {
		t.Errorf("child %d still alive after Stop", h.identity.PID)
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

func stopHandle(t *testing.T, h *Handle) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.Stop(ctx, StopOptions{Grace: 200 * time.Millisecond}); err != nil {
		t.Errorf("cleanup Stop: %v", err)
	}
}

func processGone(pid int) bool {
	err := syscall.Kill(pid, 0)
	return errors.Is(err, syscall.ESRCH)
}
