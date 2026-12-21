//go:build linux || darwin

package procs

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestLifecycle_NaturalExit_ReportsExitedCleanly(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h, err := Launch(ctx, helperCommand("waitability-child-fast"), helperCommand("waitability-child-fast"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()

	out := h.Run(ctx, nil)
	if out.Cause != "exited" || out.ExitCode != 0 || out.ExitErr != nil || out.CleanupErr != nil {
		t.Fatalf("outcome = %+v", out)
	}
}

// TestLifecycle_NaturalLeaderExit_KillsSurvivingDescendant_ClosesOutput
// proves the exact survivor scenario this layer exists to close: a
// leader that already exited on its own can still leave a live
// descendant behind in the same group, holding the agent's own output
// open. Run must clean that descendant up too, identically to a
// cancellation, before the caller ever sees EOF -- and this checks
// that directly, by PID, not only via the indirect EOF signal.
//
// The helper leader only reports "ready <pid>" (letting this test
// learn which process to check) once its own descendant has itself
// deterministically proved it is running and holding the output open;
// see spawnDescendantInheritingStdoutThenExit.
func TestLifecycle_NaturalLeaderExit_KillsSurvivingDescendant_ClosesOutput(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h, err := Launch(ctx, helperCommand("waitability-child-fast"), helperCommand("spawn-grandchild-then-exit"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()

	line, err := bufio.NewReader(h.Stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("reading descendant readiness: %v", err)
	}
	var descendantPID int
	if _, err := fmt.Sscanf(line, "ready %d\n", &descendantPID); err != nil {
		t.Fatalf("parsing descendant pid from %q: %v", line, err)
	}

	out := h.Run(ctx, nil)
	if out.Cause != "exited" {
		t.Fatalf("cause = %q, want exited", out.Cause)
	}
	if out.CleanupErr != nil {
		t.Fatalf("cleanupErr = %v", out.CleanupErr)
	}
	if _, err := h.Stdout.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("stdout still open: descendant was not cleaned up: %v", err)
	}
	if IsAlive(descendantPID) {
		t.Fatalf("descendant %d still alive after cleanup", descendantPID)
	}
}

func TestLifecycle_ContextCancel_KillsAgent_ReportsCanceled(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h, err := Launch(ctx, helperCommand("waitability-child-fast"), helperCommand("sleep-ignore-term"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()

	ready := make([]byte, 6)
	if _, err := io.ReadFull(h.Stdout, ready); err != nil || string(ready) != "ready\n" {
		t.Fatalf("stdout = %q, %v", ready, err)
	}

	runCtx, runCancel := context.WithCancel(context.Background())
	runCancel()
	out := h.Run(runCtx, nil)
	if out.Cause != "canceled" {
		t.Fatalf("cause = %q, want canceled", out.Cause)
	}
	if out.CleanupErr != nil {
		t.Fatalf("cleanupErr = %v", out.CleanupErr)
	}
	if _, err := h.Stdout.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("stdout did not close: %v", err)
	}
}

// TestLifecycle_ControlEOF_KillsAgent_ReportsControlEOF exercises the
// caller-owned control channel as a cause independent from ctx: a
// disconnect that is not itself a cancellation.
func TestLifecycle_ControlEOF_KillsAgent_ReportsControlEOF(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h, err := Launch(ctx, helperCommand("waitability-child-fast"), helperCommand("sleep-ignore-term"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()

	control := make(chan struct{})
	close(control)
	out := h.Run(ctx, control)
	if out.Cause != "control-eof" {
		t.Fatalf("cause = %q, want control-eof", out.Cause)
	}
	if out.CleanupErr != nil {
		t.Fatalf("cleanupErr = %v", out.CleanupErr)
	}
}

// TestLifecycle_ConcurrentCallers_AllObserveCanceled proves Run is safe
// to call repeatedly and concurrently: every caller independently races
// the same shared exit report, and the idempotent stop request can
// never be interleaved with, or duplicated by, a second caller.
func TestLifecycle_ConcurrentCallers_AllObserveCanceled(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h, err := Launch(ctx, helperCommand("waitability-child-fast"), helperCommand("sleep-ignore-term"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()

	runCtx, runCancel := context.WithCancel(context.Background())
	const n = 8
	results := make([]LifecycleOutcome, n)
	var wg sync.WaitGroup
	wg.Add(n)
	for i := range results {
		go func(i int) {
			defer wg.Done()
			results[i] = h.Run(runCtx, nil)
		}(i)
	}
	time.Sleep(20 * time.Millisecond)
	runCancel()
	wg.Wait()

	for i, out := range results {
		if out.Cause != "canceled" {
			t.Fatalf("result %d: cause = %q, want canceled", i, out.Cause)
		}
		if out.CleanupErr != nil {
			t.Fatalf("result %d: cleanupErr = %v", i, out.CleanupErr)
		}
	}
}

// TestConfirmOwnedGroup_RefusesStaleIdentity simulates PID reuse and a
// moved group against a real, live process, proving confirmOwnedGroup
// refuses both without needing to signal anything.
func TestConfirmOwnedGroup_RefusesStaleIdentity(t *testing.T) {
	h, err := Start(helperCommand("sleep-ignore-term"))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = h.Stop(context.Background(), StopOptions{}) }()
	id := h.Identity()

	cases := []struct {
		name string
		id   Identity
	}{
		{"mismatched start time", Identity{PID: id.PID, StartTime: id.StartTime + 1, GroupID: id.GroupID}},
		{"group moved off the recorded leader", Identity{PID: id.PID, StartTime: id.StartTime, GroupID: id.GroupID + 1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := confirmOwnedGroup(tc.id); !errors.Is(err, ErrStaleIdentity) {
				t.Fatalf("confirmOwnedGroup(%+v) = %v, want ErrStaleIdentity", tc.id, err)
			}
		})
	}
}

// TestKillAndConfirmAgent_StaleIdentity_NeverSignals proves the cleanup
// path's own safety invariant directly: a stale identity must reach
// neither signalGroupFn nor any real kill, only the bounded, signal-
// free sole Wait that retains sole-reaper duty regardless.
func TestKillAndConfirmAgent_StaleIdentity_NeverSignals(t *testing.T) {
	cmd := helperCommand("sleep-ignore-term")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = cmd.Process.Kill() }()
	if _, err := bufio.NewReader(stdout).ReadString('\n'); err != nil {
		t.Fatalf("waiting for helper ready signal: %v", err)
	}

	start, err := readStartTime(cmd.Process.Pid)
	if err != nil {
		t.Fatalf("readStartTime: %v", err)
	}
	group, err := processGroupID(cmd.Process.Pid)
	if err != nil {
		t.Fatalf("processGroupID: %v", err)
	}
	stale := Identity{PID: cmd.Process.Pid, StartTime: start + 1, GroupID: group}

	var calls int32
	orig := signalGroupFn
	signalGroupFn = func(pgid int, sig syscall.Signal) error {
		atomic.AddInt32(&calls, 1)
		return orig(pgid, sig)
	}
	defer func() { signalGroupFn = orig }()

	_, cleanupErr := killAndConfirmAgent(cmd, stale, 300*time.Millisecond)
	if !errors.Is(cleanupErr, ErrStaleIdentity) {
		t.Fatalf("cleanupErr = %v, want ErrStaleIdentity", cleanupErr)
	}
	if n := atomic.LoadInt32(&calls); n != 0 {
		t.Fatalf("signaled a group despite a stale identity: %d call(s)", n)
	}
}

// TestAwaitExitOrStop_NaturalExitWins and
// TestAwaitExitOrStop_StopWins_WhenAgentNeverExits give deterministic,
// non-flaky proof of the race's two outcomes: a fast-exiting process
// wins on its own, and a still-running one only ends once stop reports
// EOF.
func TestAwaitExitOrStop_NaturalExitWins(t *testing.T) {
	h, err := Start(helperCommand("waitability-child-fast"))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _, _ = h.Wait() }()
	stopR, stopW, err := os.Pipe()
	if err != nil {
		t.Fatalf("Pipe: %v", err)
	}
	defer func() { _ = stopR.Close(); _ = stopW.Close() }()

	done := make(chan struct{})
	go func() { awaitExitOrStop(h.Identity(), stopR); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("awaitExitOrStop did not return for a fast-exiting process")
	}
}

func TestAwaitExitOrStop_StopWins_WhenAgentNeverExits(t *testing.T) {
	h, err := Start(helperCommand("sleep-ignore-term"))
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer func() { _ = h.Stop(context.Background(), StopOptions{}) }()
	stopR, stopW, err := os.Pipe()
	if err != nil {
		t.Fatalf("Pipe: %v", err)
	}
	defer func() { _ = stopR.Close() }()
	if err := stopW.Close(); err != nil {
		t.Fatalf("closing stopW: %v", err)
	}

	done := make(chan struct{})
	go func() { awaitExitOrStop(h.Identity(), stopR); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("awaitExitOrStop did not return on stop EOF for a still-running process")
	}
}

// TestLifecycle_DescriptorOwnership_NoLeakAcrossManyRuns lowers this
// process's own file-descriptor limit so that any descriptor Launch or
// Run fails to release shows up as a real, immediate error within a
// bounded number of iterations, rather than requiring OS-specific
// descriptor enumeration. 300 leaves headroom for the race detector's
// own, much higher baseline fd/thread usage under "go test -race":
// a tighter limit (128 measured) starves the runtime itself instead of
// cleanly surfacing a leak, hanging the whole process rather than
// failing this test.
func TestLifecycle_DescriptorOwnership_NoLeakAcrossManyRuns(t *testing.T) {
	var original syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &original); err != nil {
		t.Fatalf("Getrlimit: %v", err)
	}
	lowered := original
	lowered.Cur = 300
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &lowered); err != nil {
		t.Skipf("cannot lower RLIMIT_NOFILE: %v", err)
	}
	defer func() { _ = syscall.Setrlimit(syscall.RLIMIT_NOFILE, &original) }()

	for i := 0; i < 60; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		h, err := Launch(ctx, helperCommand("waitability-child-fast"), helperCommand("waitability-child-fast"))
		if err != nil {
			cancel()
			t.Fatalf("iteration %d: Launch: %v", i, err)
		}
		out := h.Run(ctx, nil)
		if out.Cause != "exited" || out.CleanupErr != nil {
			h.Close()
			cancel()
			t.Fatalf("iteration %d: outcome = %+v", i, out)
		}
		h.Close()
		cancel()
	}
}
