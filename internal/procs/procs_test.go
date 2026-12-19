package procs

import (
	"context"
	"errors"
	"os/exec"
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
	h := startReadyHelper(t, "sleep-ignore-term")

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
	h := startReadyHelper(t, "sleep-ignore-term")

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
