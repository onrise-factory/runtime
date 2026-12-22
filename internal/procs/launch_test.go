//go:build linux || darwin

package procs

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

// TestLaunchSubreaperFailureAbortsBeforeStartingAnything proves that a
// launch parent unable to establish itself as a child subreaper -- here
// simulated via launchSubreaperFault, mirroring launchIdentityReadFault
// above -- reports that explicitly and starts neither the probe nor the
// agent, rather than silently proceeding without the guarantee
// reapAdoptedDescendants depends on and implicitly claiming a safety it
// can no longer prove.
func TestLaunchSubreaperFailureAbortsBeforeStartingAnything(t *testing.T) {
	launchSubreaperFault = true
	defer func() { launchSubreaperFault = false }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h, err := Launch(ctx, helperCommand("waitability-child-fast"), helperCommand("waitability-child-delay"))
	if h == nil || !errors.Is(err, ErrProbeUnverified) {
		t.Fatalf("handle=%v err=%v", h, err)
	}
	defer h.Close()
	if !strings.Contains(err.Error(), "subreaper") {
		t.Fatalf("err = %v, want it to mention the subreaper failure", err)
	}
	if h.PID() != 0 {
		t.Fatalf("PID = %d, want 0: the agent must never have been started", h.PID())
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

func TestLaunchCancelBeforeAuthorizationPreventsSpawn(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "agent-started")
	agent := helperCommand("mark-start")
	agent.Env = append(agent.Env, startMarkerEnv+"="+marker)
	entered, release := make(chan struct{}), make(chan struct{})
	beforeLaunchAuthorization = func() { close(entered); <-release }
	defer func() { beforeLaunchAuthorization = nil }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		h   *LaunchHandle
		err error
	}
	done := make(chan result, 1)
	go func() { h, err := Launch(ctx, helperCommand("waitability-child-fast"), agent); done <- result{h, err} }()
	<-entered
	cancel()
	close(release)
	r := <-done
	if r.h == nil || !errors.Is(r.err, ErrLaunchUncertain) {
		t.Fatalf("handle=%v err=%v", r.h, r.err)
	}
	defer r.h.Close()
	settle, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if _, err := r.h.ResolveStartup(settle); !errors.Is(err, context.Canceled) {
		t.Fatalf("startup=%v", err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("agent start marker exists: %v", err)
	}
}

func TestLaunchCancelAfterAuthorizationRetainsReadyIdentity(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "agent-started")
	gate := filepath.Join(t.TempDir(), "release-ready")
	agent := helperCommand("mark-start")
	agent.Env = append(agent.Env, startMarkerEnv+"="+marker)
	launchReadyGatePath = gate
	defer func() { launchReadyGatePath = "" }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		h   *LaunchHandle
		err error
	}
	done := make(chan result, 1)
	go func() { h, err := Launch(ctx, helperCommand("waitability-child-fast"), agent); done <- result{h, err} }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		//nolint:gosec // test-owned marker under t.TempDir
		if data, err := os.ReadFile(marker); err == nil && string(data) == "started" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("agent did not start before ready gate")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	r := <-done
	if r.h == nil || !errors.Is(r.err, ErrLaunchCommittedPending) {
		t.Fatalf("handle=%v err=%v", r.h, r.err)
	}
	defer r.h.Close()
	if err := os.WriteFile(gate, []byte("release"), 0600); err != nil {
		t.Fatal(err)
	} //nolint:gosec // test-owned gate under t.TempDir
	settle, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	id, err := r.h.ResolveStartup(settle)
	if err != nil || id.PID <= 1 || id.GroupID != id.PID || id.StartTime == 0 || r.h.Identity() != id || r.h.PID() != id.PID {
		t.Fatalf("resolved identity=%+v error=%v handle id=%+v pid=%d", id, err, r.h.Identity(), r.h.PID())
	}
	if code, err := r.h.Wait(settle); code != 0 || err != nil {
		t.Fatalf("wait=%d,%v", code, err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "started" { //nolint:gosec // marker is created under this test's t.TempDir
		t.Fatalf("agent marker=%q error=%v", data, err)
	}
}
