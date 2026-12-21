//go:build linux || darwin

package procs

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestLaunchHandoffAndDrain(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	probe := helperCommand("waitability-child-fast")
	agent := helperCommand("sleep-ignore-term")
	h, err := Launch(ctx, probe, agent)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	id := h.Identity()
	if id.PID <= 1 || id.GroupID != id.PID || id.StartTime == 0 {
		t.Fatalf("invalid handoff identity: %+v", id)
	}
	ready := make([]byte, 6)
	if _, err := io.ReadFull(h.Stdout, ready); err != nil || string(ready) != "ready\n" {
		t.Fatalf("stdout = %q, %v", ready, err)
	}
	if err := syscall.Kill(id.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Stdout.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("stdout remains open: %v", err)
	}
}

func TestLaunchRejectsUnsafeCommandsBeforeSpawn(t *testing.T) {
	cases := []func(*exec.Cmd){
		func(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Pgid: 123} },
		func(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setsid: true} },
		func(c *exec.Cmd) { c.Cancel = func() error { return nil } },
		func(c *exec.Cmd) { c.WaitDelay = time.Second },
		func(c *exec.Cmd) { c.Stdout = os.Stdout },
	}
	for i, mutate := range cases {
		probe, agent := helperCommand("waitability-child-fast"), helperCommand("sleep-ignore-term")
		mutate(agent)
		if h, err := Launch(context.Background(), probe, agent); h != nil || !errors.Is(err, ErrUnsafeCommand) || agent.Process != nil {
			t.Errorf("case %d: handle=%v err=%v process=%v", i, h, err, agent.Process)
		}
	}
}

func TestLaunchRejectsAutoReapBeforeAgent(t *testing.T) {
	out, err := helperCommand("launch-ignored-parent").CombinedOutput()
	if err != nil || string(out) != "waited\n" {
		t.Fatalf("output=%q error=%v", out, err)
	}
}

func TestLaunchIdentityFailureNeverSignals(t *testing.T) {
	launchIdentityReadFault = true
	defer func() { launchIdentityReadFault = false }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h, err := Launch(ctx, helperCommand("waitability-child-fast"), helperCommand("waitability-child-delay"))
	if h == nil || !errors.Is(err, ErrLaunchUncertain) {
		t.Fatalf("handle=%v err=%v", h, err)
	}
	defer h.Close()
	if h.PID() <= 1 || h.Identity() != (Identity{}) {
		t.Fatalf("unverified identity: pid=%d id=%+v", h.PID(), h.Identity())
	}
	if code, err := h.Wait(ctx); err != nil || code != 0 {
		t.Fatalf("agent was signaled or not waited: code=%d err=%v", code, err)
	}
}

func TestLaunchCancellationBoundsCallerAndPreventsAgentStart(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	h, err := Launch(ctx, helperCommand("waitability-child-delay"), helperCommand("sleep-ignore-term"))
	if h == nil || !errors.Is(err, ErrLaunchUncertain) {
		t.Fatalf("handle=%v err=%v", h, err)
	}
	defer h.Close()
	settle, stop := context.WithTimeout(context.Background(), 2*time.Second)
	defer stop()
	if _, err := h.Wait(settle); !errors.Is(err, ErrLaunchUncertain) {
		t.Fatalf("wait: %v", err)
	}
}

func TestLaunchProbeFailureClosesChildDescriptors(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h, err := Launch(ctx, exec.Command("false"), helperCommand("sleep-ignore-term")) //nolint:gosec // fixed test command
	if h == nil || !errors.Is(err, ErrProbeUnverified) {
		t.Fatalf("handle=%v err=%v", h, err)
	}
	defer h.Close()
	if h.Identity() != (Identity{}) {
		t.Fatalf("unexpected agent identity: %+v", h.Identity())
	}
	if _, err := h.Stdout.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("stdout did not close: %v", err)
	}
	if _, err := h.Wait(ctx); !errors.Is(err, ErrLaunchUncertain) {
		t.Fatalf("wait=%v", err)
	}
}

func TestLaunchWaitTimeoutRetainsSoleWaiter(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h, err := Launch(ctx, helperCommand("waitability-child-fast"), helperCommand("waitability-child-delay"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	short, stop := context.WithTimeout(context.Background(), time.Millisecond)
	defer stop()
	if _, err := h.Wait(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("short wait=%v", err)
	}
	for i := 0; i < 2; i++ {
		if code, err := h.Wait(ctx); code != 0 || err != nil {
			t.Fatalf("wait %d=%d,%v", i, code, err)
		}
	}
}

func TestLaunchProbeTimeoutNeverStartsAgent(t *testing.T) {
	launchProbeTimeout = time.Millisecond
	defer func() { launchProbeTimeout = probeLimit }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h, err := Launch(ctx, helperCommand("waitability-child-delay"), helperCommand("sleep-ignore-term"))
	if h == nil || !errors.Is(err, ErrProbeUnverified) {
		t.Fatalf("handle=%v err=%v", h, err)
	}
	defer h.Close()
	if h.Identity() != (Identity{}) {
		t.Fatalf("agent started: %+v", h.Identity())
	}
	if _, err := h.Stdout.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("stdout=%v", err)
	}
	if _, err := h.Wait(ctx); !errors.Is(err, ErrLaunchUncertain) {
		t.Fatalf("wait=%v", err)
	}
}
