//go:build linux || darwin

package procs

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// readEOFBounded asserts f hits EOF without a regression (a reappeared
// leak, a descendant never actually cleaned up) hanging the test
// itself: a plain, unbounded Read here would block forever instead of
// failing.
func readEOFBounded(t *testing.T, f *os.File) {
	t.Helper()
	if err := f.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	if _, err := f.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("Read: %v, want EOF", err)
	}
}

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
	readEOFBounded(t, h.Stdout)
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
	readEOFBounded(t, h.Stdout)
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

// TestLifecycle_ConcurrentCallers_ConsistentAcrossMixedTriggers proves
// Run is safe to call repeatedly and concurrently, and that its cause
// stays consistent even when callers don't share one ctx: one caller's
// own ctx actually fires ("canceled"); the rest pass a ctx that never
// does, relying only on the stop that caller caused. Those must never
// be misattributed as "exited" (the agent never ends on its own here)
// -- only "canceled" or the generic, still-true "stopped" are correct,
// so this avoids the brittle, single-shared-ctx assertion that only
// "canceled" is ever the first caller.
func TestLifecycle_ConcurrentCallers_ConsistentAcrossMixedTriggers(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h, err := Launch(ctx, helperCommand("waitability-child-fast"), helperCommand("sleep-ignore-term"))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()

	triggerCtx, triggerCancel := context.WithCancel(context.Background())
	const n = 8
	results := make([]LifecycleOutcome, n)
	var wg sync.WaitGroup
	wg.Add(n)
	for i := range results {
		go func(i int) {
			defer wg.Done()
			if i == 0 {
				results[i] = h.Run(triggerCtx, nil)
				return
			}
			results[i] = h.Run(context.Background(), nil)
		}(i)
	}
	time.Sleep(20 * time.Millisecond)
	triggerCancel()
	wg.Wait()

	for i, out := range results {
		if out.Cause != "canceled" && out.Cause != "stopped" {
			t.Fatalf("result %d: cause = %q, want canceled or stopped", i, out.Cause)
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

// TestKillAndConfirmAgent_InconclusiveSignal_FallsBackToGroupIsEmpty
// proves an ESRCH/EPERM reported by the SIGKILL send is never treated
// as either outcome on its own: the real SIGKILL underneath this
// mislabeled send still reaches and empties the group, so cleanup must
// still report success through groupIsEmpty, the same
// ErrCleanupUncertain-free result a caller of Run would see.
func TestKillAndConfirmAgent_InconclusiveSignal_FallsBackToGroupIsEmpty(t *testing.T) {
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
	id := Identity{PID: cmd.Process.Pid, StartTime: mustStartTime(t, cmd.Process.Pid), GroupID: cmd.Process.Pid}

	orig := signalGroupFn
	signalGroupFn = func(pgid int, sig syscall.Signal) error {
		_ = signalGroup(pgid, sig)
		return syscall.ESRCH
	}
	defer func() { signalGroupFn = orig }()

	_, cleanupErr := killAndConfirmAgent(cmd, id, 2*time.Second)
	if cleanupErr != nil {
		t.Fatalf("cleanupErr = %v, want nil", cleanupErr)
	}
}

// killPIDAndReap independently reaps a process, bounded by timeout,
// regardless of whether production code's own signal or an earlier
// setup/assertion step ever ran -- teardown must never depend on
// either, or it can block for an hour-long SIGTERM-ignoring sleep. It
// signals and waits through proc, Go's own pidfd-backed os.Process,
// never a raw PID that could since be reused by an unrelated process.
// alreadyReaped (nil if that could never apply) skips the signal and
// wait once production code's own real Wait already completed, so
// this is never a second signal after a reap, nor a competing wait.
func killPIDAndReap(t *testing.T, proc *os.Process, alreadyReaped func() bool, wait func() error, timeout time.Duration) {
	t.Helper()
	if alreadyReaped != nil && alreadyReaped() {
		return
	}
	_ = proc.Signal(syscall.SIGKILL)
	done := make(chan struct{})
	go func() { _ = wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(timeout):
		t.Errorf("pid %d did not reap within %s", proc.Pid, timeout)
	}
}

// TestKillAndConfirmAgent_ScanStillNotEmpty_SurfacesCleanupUncertain
// proves the opposite of the case above: an inconclusive signal error
// that never actually reached a real descendant, which is genuinely
// still alive in the same group, must surface ErrCleanupUncertain, not
// a false success -- the leader itself exits on its own either way, so
// this also proves the scan, not the leader's own Wait, is what
// decides the outcome here.
func TestKillAndConfirmAgent_ScanStillNotEmpty_SurfacesCleanupUncertain(t *testing.T) {
	leader := helperCommand("waitability-child-delay")
	leader.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := leader.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	// Registered before any later, fallible step; must still reap
	// leader even if killAndConfirmAgent is never reached.
	// ProcessState is only ever set by a real Wait that completed.
	defer killPIDAndReap(t, leader.Process, func() bool { return leader.ProcessState != nil },
		func() error { _, err := leader.Process.Wait(); return err }, 2*time.Second)
	id := Identity{PID: leader.Process.Pid, StartTime: mustStartTime(t, leader.Process.Pid), GroupID: leader.Process.Pid}

	// The descendant moves into leader's group, so its own stale,
	// pre-join GroupID is never where it lives: target it by PID.
	descendant := startReadyHelperJoiningGroup(t, leader.Process.Pid)
	defer killPIDAndReap(t, descendant.cmd.Process, nil, func() error { _, err := descendant.Wait(); return err }, 2*time.Second)

	// Proves the real, current membership instead of assuming the
	// later self-Setpgid into leader's existing group was honored.
	actualGroup, err := processGroupID(descendant.Identity().PID)
	if err != nil {
		t.Fatalf("processGroupID(descendant): %v", err)
	}
	if actualGroup != leader.Process.Pid {
		t.Fatalf("descendant group = %d, want %d (leader's): join did not take effect", actualGroup, leader.Process.Pid)
	}

	orig := signalGroupFn
	signalGroupFn = func(int, syscall.Signal) error { return syscall.ESRCH }
	defer func() { signalGroupFn = orig }()

	_, cleanupErr := killAndConfirmAgent(leader, id, 2*time.Second)
	if !errors.Is(cleanupErr, ErrCleanupUncertain) {
		t.Fatalf("cleanupErr = %v, want ErrCleanupUncertain", cleanupErr)
	}
}

// TestWaitAndRun_RealTimeoutCleanupError_SurvivesTransportToPublicAPI
// calls the real runAgentLifecycle directly, in process -- it is just
// a function, so no re-exec is needed -- with a real child, a stop
// pipe reporting EOF immediately, and an injected cmdWaitFn forcing
// killAndConfirmAgent's own bounded-wait timeout. That naturally
// yields both a non-empty Error and CleanupError, via this exact
// function's own enc.Encode over the real JSON codec, checked through
// the public Wait and Run: fails if either field is ever dropped, or
// either method mis-parses what was actually produced -- not a
// hand-built reply.
func TestWaitAndRun_RealTimeoutCleanupError_SurvivesTransportToPublicAPI(t *testing.T) {
	cmd := helperCommand("sleep-ignore-term")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer killPIDAndReap(t, cmd.Process, func() bool { return cmd.ProcessState != nil },
		func() error { _, err := cmd.Process.Wait(); return err }, 2*time.Second)
	if _, err := bufio.NewReader(stdout).ReadString('\n'); err != nil {
		t.Fatalf("waiting for helper ready signal: %v", err)
	}
	id := Identity{PID: cmd.Process.Pid, StartTime: mustStartTime(t, cmd.Process.Pid), GroupID: cmd.Process.Pid}

	// stop reports EOF immediately, running cleanup right away.
	stopR, stopW, err := os.Pipe()
	if err != nil {
		t.Fatalf("Pipe: %v", err)
	}
	_ = stopW.Close()
	defer func() { _ = stopR.Close() }()

	orig := cmdWaitFn
	block := make(chan struct{})
	cmdWaitFn = func(*exec.Cmd) error { <-block; return nil }
	var statusBuf bytes.Buffer
	runAgentLifecycle(json.NewEncoder(&statusBuf), cmd, id, stopR)
	cmdWaitFn = orig
	close(block)

	var reply launchReply
	if err := json.NewDecoder(&statusBuf).Decode(&reply); err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if reply.Error == "" || reply.CleanupError == "" || !strings.Contains(reply.CleanupError, ErrCleanupUncertain.Error()) {
		t.Fatalf("reply = %+v, want Error and CleanupError (mentioning %q) both set", reply, ErrCleanupUncertain.Error())
	}

	newHandle := func() *LaunchHandle {
		h := &LaunchHandle{exitReady: make(chan struct{}), exitOK: true, exitReply: reply}
		close(h.exitReady)
		return h
	}

	code, waitErr := newHandle().Wait(context.Background())
	if code != -1 || !errors.Is(waitErr, ErrLaunchUncertain) || !errors.Is(waitErr, ErrCleanupUncertain) {
		t.Fatalf("Wait: code=%d, err=%v, want -1 and errors.Is true for both sentinels", code, waitErr)
	}

	out := newHandle().Run(context.Background(), nil)
	if out.ExitErr == nil || out.CleanupErr == nil || !errors.Is(out.CleanupErr, ErrCleanupUncertain) {
		t.Fatalf("outcome = %+v, want both set and CleanupErr to be ErrCleanupUncertain", out)
	}
}

func mustStartTime(t *testing.T, pid int) int64 {
	t.Helper()
	st, err := readStartTime(pid)
	if err != nil {
		t.Fatalf("readStartTime(%d): %v", pid, err)
	}
	return st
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
