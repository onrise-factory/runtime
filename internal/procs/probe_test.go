//go:build linux || darwin

package procs

import (
	"context"
	"testing"
	"time"
)

// TestDefaultProbe_ExitsCleanlyOnItsOwn exercises DefaultProbe on its own,
// outside any Launch call: it must be a real, short-lived command that
// starts and exits 0 without any input, since Launch's own launch parent
// re-execs and runs it exactly that way as the trusted pre-spawn probe.
func TestDefaultProbe_ExitsCleanlyOnItsOwn(t *testing.T) {
	cmd, err := DefaultProbe()
	if err != nil {
		t.Fatalf("DefaultProbe: %v", err)
	}
	if err := cmd.Run(); err != nil {
		t.Fatalf("default probe did not exit cleanly: %v", err)
	}
}

// TestDefaultProbe_SatisfiesLaunch exercises DefaultProbe exactly as a
// production caller with no dedicated probe binary of its own would: as
// Launch's probe argument, with a real agent behind it.
func TestDefaultProbe_SatisfiesLaunch(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	probe, err := DefaultProbe()
	if err != nil {
		t.Fatalf("DefaultProbe: %v", err)
	}
	agent := helperCommand("waitability-child-fast")
	h, err := Launch(ctx, probe, agent)
	if err != nil {
		t.Fatalf("Launch with default probe: %v", err)
	}
	defer h.Close()
	if id := h.Identity(); id.PID <= 1 {
		t.Fatalf("invalid identity after default-probe launch: %+v", id)
	}
	if _, err := h.Wait(ctx); err != nil {
		t.Fatalf("Wait: %v", err)
	}
}
