package procs

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestSupervisor_Launch_ProbeSucceeds_StartsAgentInOwnSeparateGroup(t *testing.T) {
	probe := exec.Command("true") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	agent := helperCommand("sleep-ignore-term")

	sv := mustLaunch(t, &Supervisor{}, probe, agent)
	ensureHandleCleanup(t, sv.agent)

	ownPgid, err := syscall.Getpgid(0)
	if err != nil {
		t.Fatalf("Getpgid: %v", err)
	}
	id := sv.Identity()
	if id.GroupID != id.PID {
		t.Errorf("agent GroupID = %d, want equal to its own PID %d", id.GroupID, id.PID)
	}
	if id.GroupID == ownPgid {
		t.Errorf("agent shares this test binary's own process group %d", ownPgid)
	}

	line, err := bufio.NewReader(sv.Stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "ready" {
		t.Fatalf("draining agent Stdout: line=%q err=%v", line, err)
	}
}

func TestSupervisor_Launch_NonZeroProbeExit_NeverStartsAgent(t *testing.T) {
	probe := exec.Command("false")       //nolint:gosec // test-only: fixed args, no attacker-controlled input
	agent := exec.Command("sleep", "30") //nolint:gosec // test-only: fixed args, no attacker-controlled input

	sv, err := (&Supervisor{}).Launch(probe, agent)
	if sv != nil {
		t.Fatalf("Launch returned a non-nil Supervised for a failing probe")
	}
	if !errors.Is(err, ErrProbeUnverified) {
		t.Fatalf("Launch err = %v, want ErrProbeUnverified", err)
	}
	if agent.Process != nil {
		t.Fatalf("agent was started despite the probe gate failing")
	}
	waitUntilGone(t, probe.Process.Pid)
}

func TestSupervisor_Launch_ProbeTimeout_NeverSignalsProbe_OnlyItsOwnSelfTerminationEndsIt(t *testing.T) {
	const probeSleep = 300 * time.Millisecond
	probe := exec.Command("sleep", "0.3") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	agent := exec.Command("sleep", "30")  //nolint:gosec // test-only: fixed args, no attacker-controlled input

	start := time.Now()
	sv, err := (&Supervisor{ProbeTimeout: 50 * time.Millisecond}).Launch(probe, agent)
	elapsed := time.Since(start)

	if sv != nil {
		t.Fatalf("Launch returned a non-nil Supervised for a hung probe")
	}
	if !errors.Is(err, ErrProbeTimedOut) {
		t.Fatalf("Launch err = %v, want ErrProbeTimedOut", err)
	}
	if agent.Process != nil {
		t.Fatalf("agent was started despite the probe timing out")
	}
	// A signalled probe would have returned shortly after the 50ms
	// timeout; taking roughly as long as its own unsignalled sleep
	// proves no signal was ever sent.
	if elapsed < probeSleep/2 {
		t.Fatalf("Launch returned after %s, want roughly >= %s (the probe's own unsignalled self-termination): looks like the probe was signalled", elapsed, probeSleep)
	}
	waitUntilGone(t, probe.Process.Pid)
}

func TestSupervisor_Launch_SigchldIgnored_FailsClosedWithoutStartingAgent(t *testing.T) {
	out, err := helperCommand("supervisor-sigchld-ignored").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "auto-reap detected, agent never started" {
		t.Fatalf("helper: output %q, error %v", out, err)
	}
}

// runSupervisorSigchldIgnoredHelper runs inside a re-exec'd helper
// process (see helper_test.go's runHelperMode) with SIGCHLD ignored for
// the whole process -- the one way to put a REAL process into the
// auto-reap state ErrProbeAutoReaped exists to catch.
func runSupervisorSigchldIgnoredHelper() int {
	signal.Ignore(syscall.SIGCHLD)

	// A brief delay, not an instant exit, leaves ObserveChildExit a
	// window to register before the kernel auto-reaps the probe.
	probe := exec.Command("sleep", "0.2") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	agent := exec.Command("true")         //nolint:gosec // test-only: fixed args, no attacker-controlled input

	sv, err := (&Supervisor{ProbeTimeout: 2 * time.Second}).Launch(probe, agent)
	if sv != nil {
		fmt.Fprintln(os.Stderr, "Launch returned a non-nil Supervised despite SIGCHLD being ignored")
		return 1
	}
	if !errors.Is(err, ErrProbeAutoReaped) {
		fmt.Fprintf(os.Stderr, "Launch err = %v, want ErrProbeAutoReaped\n", err)
		return 1
	}
	if agent.Process != nil {
		fmt.Fprintln(os.Stderr, "agent was started despite the probe gate failing")
		return 1
	}
	_, _ = fmt.Fprintln(os.Stdout, "auto-reap detected, agent never started")
	return 0
}

func TestSupervisor_Launch_AgentStartFails_DoesNotLeakPipeDescriptors(t *testing.T) {
	var saved syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &saved); err != nil {
		t.Fatalf("Getrlimit: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Setrlimit(syscall.RLIMIT_NOFILE, &saved) })

	lowered := saved
	lowered.Cur = 128
	if lowered.Cur > saved.Max {
		t.Skip("RLIMIT_NOFILE max is below the limit this test needs")
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &lowered); err != nil {
		t.Skipf("Setrlimit: %v", err)
	}

	// 30 iterations * 6 pipe fds = 180, comfortably past the 128 soft
	// limit above: if launchAgent's failure path ever left pipe ends
	// open, this loop starts failing with a pipe-creation error (not the
	// expected "starting agent" exec error) well before it completes.
	for i := range 30 {
		probe := exec.Command("true")                              //nolint:gosec // test-only: fixed args, no attacker-controlled input
		agent := exec.Command("/nonexistent/does-not-exist-binary") //nolint:gosec // test-only: fixed args, no attacker-controlled input

		sv, err := (&Supervisor{}).Launch(probe, agent)
		if sv != nil {
			t.Fatalf("iteration %d: Launch returned a non-nil Supervised for a nonexistent agent binary", i)
		}
		if err == nil {
			t.Fatalf("iteration %d: Launch unexpectedly succeeded", i)
		}
		if strings.Contains(err.Error(), "pipe") {
			t.Fatalf("iteration %d: Launch failed creating a pipe (likely a leaked descriptor from an earlier iteration): %v", i, err)
		}
	}
}

func TestSupervisor_Run_AgentExitsOnItsOwn_ReapsAndReportsCleanExit(t *testing.T) {
	probe := exec.Command("true") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	agent := exec.Command("true") //nolint:gosec // test-only: fixed args, no attacker-controlled input

	sv := mustLaunch(t, &Supervisor{}, probe, agent)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out := sv.Run(ctx, nil)

	if out.Cause != "exited" {
		t.Fatalf("Cause = %q, want %q", out.Cause, "exited")
	}
	if out.ExitErr != nil {
		t.Fatalf("ExitErr = %v, want nil", out.ExitErr)
	}
	if out.ExitState == nil || !out.ExitState.Success() {
		t.Fatalf("ExitState = %v, want a successful exit", out.ExitState)
	}
	if out.CleanupErr != nil {
		t.Fatalf("CleanupErr = %v, want nil (agent exited cleanly with no descendants left behind)", out.CleanupErr)
	}
}

func TestSupervisor_Run_LeaderExitsNaturally_StillKillsSurvivingDescendant(t *testing.T) {
	probe := exec.Command("true") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	agent := helperCommand("spawn-grandchild-then-exit")

	sv := mustLaunch(t, &Supervisor{}, probe, agent)

	line, err := bufio.NewReader(sv.Stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("draining agent Stdout for the descendant's PID: %v", err)
	}
	grandchildPID := parseDescendantPID(t, line)
	t.Cleanup(func() { killAndReap(t, grandchildPID) })
	ensureHandleCleanup(t, sv.agent)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out := sv.Run(ctx, nil)

	if out.Cause != "exited" {
		t.Fatalf("Cause = %q, want %q", out.Cause, "exited")
	}
	if out.ExitErr != nil {
		t.Fatalf("ExitErr = %v, want nil", out.ExitErr)
	}
	if out.ExitState == nil || !out.ExitState.Success() {
		t.Fatalf("ExitState = %v, want a successful exit: the leader exits cleanly on its own", out.ExitState)
	}
	if out.CleanupErr != nil {
		t.Fatalf("CleanupErr = %v, want nil", out.CleanupErr)
	}
	if !processGone(sv.Identity().PID) {
		t.Errorf("leader %d still alive after Run", sv.Identity().PID)
	}
	if !processGone(grandchildPID) {
		t.Errorf("grandchild %d, a real survivor of the leader's natural exit, still alive after Run", grandchildPID)
	}
}

func TestSupervisor_Run_ContextCanceled_KillsAgent(t *testing.T) {
	probe := exec.Command("true") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	agent := helperCommand("sleep-ignore-term")

	sv := mustLaunch(t, &Supervisor{}, probe, agent)
	ensureHandleCleanup(t, sv.agent)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan RunOutcome, 1)
	go func() { done <- sv.Run(ctx, nil) }()
	cancel()

	out := waitForOutcome(t, done)
	if out.Cause != "canceled" {
		t.Fatalf("Cause = %q, want %q", out.Cause, "canceled")
	}
	if out.CleanupErr != nil {
		t.Fatalf("CleanupErr = %v, want nil", out.CleanupErr)
	}
	if !processGone(sv.Identity().PID) {
		t.Errorf("agent %d still alive after context cancellation", sv.Identity().PID)
	}
}

func TestSupervisor_Run_ControlEOF_KillsAgentGroupAndRealSurvivor(t *testing.T) {
	probe := exec.Command("true") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	agent := helperCommand("spawn-grandchild")

	sv := mustLaunch(t, &Supervisor{}, probe, agent)

	line, err := bufio.NewReader(sv.Stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("draining agent Stdout for the descendant's PID: %v", err)
	}
	grandchildPID := parseDescendantPID(t, line)
	t.Cleanup(func() { killAndReap(t, grandchildPID) })
	ensureHandleCleanup(t, sv.agent)

	controlR, controlW, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}

	done := make(chan RunOutcome, 1)
	go func() { done <- sv.Run(context.Background(), controlR) }()

	if err := controlW.Close(); err != nil {
		t.Fatalf("closing control write end: %v", err)
	}

	out := waitForOutcome(t, done)
	_ = controlR.Close()

	if out.Cause != "control-eof" {
		t.Fatalf("Cause = %q, want %q", out.Cause, "control-eof")
	}
	if out.CleanupErr != nil {
		t.Fatalf("CleanupErr = %v, want nil", out.CleanupErr)
	}
	if !processGone(sv.Identity().PID) {
		t.Errorf("agent %d still alive after control EOF", sv.Identity().PID)
	}
	if !processGone(grandchildPID) {
		t.Errorf("grandchild %d (real owned survivor) still alive after control EOF", grandchildPID)
	}
}

func TestSupervisor_Run_ControlReaderGoroutine_UnblocksOnNonControlOutcome(t *testing.T) {
	probe := exec.Command("true") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	agent := exec.Command("true") //nolint:gosec // test-only: fixed args, no attacker-controlled input

	sv := mustLaunch(t, &Supervisor{}, probe, agent)

	controlR, controlW, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer func() { _ = controlW.Close() }()

	// controlW is deliberately never closed and nothing is ever written
	// to it: the agent exits on its own instead, so Run must still return
	// promptly -- Run clearing control's read deadline is what unblocks
	// its reader goroutine, rather than Run waiting on it.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan RunOutcome, 1)
	go func() { done <- sv.Run(ctx, controlR) }()
	out := waitForOutcome(t, done)

	if out.Cause != "exited" {
		t.Fatalf("Cause = %q, want %q", out.Cause, "exited")
	}
	if err := controlR.Close(); err != nil {
		t.Fatalf("closing control read end: %v", err)
	}
}

func TestSupervisor_Run_KillTimeoutExpiresAfterSIGKILL_SurfacesCleanupUncertainty(t *testing.T) {
	probe := exec.Command("true") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	agent := helperCommand("sleep-ignore-term")

	// A KillTimeout this small loses the race against even a real
	// SIGKILL's reap deterministically, proving the Wait after it is
	// bounded rather than trusted to resolve "fast enough".
	sv := mustLaunch(t, &Supervisor{KillTimeout: time.Nanosecond}, probe, agent)
	ensureHandleCleanup(t, sv.agent)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out := sv.Run(ctx, nil)

	if !errors.Is(out.CleanupErr, ErrCleanupUncertain) {
		t.Fatalf("CleanupErr = %v, want ErrCleanupUncertain", out.CleanupErr)
	}
}

// TestSupervisor_Run_InconclusiveGroupSignalError_NeverTrustsItOverGroupIsEmpty
// simulates the Darwin zombie-group EPERM quirk a real SIGKILL send can
// hit: an inconclusive error must never be trusted over groupIsEmpty's
// own check, so a real survivor it never actually reached is still
// cleanup-uncertain, not a false success.
func TestSupervisor_Run_InconclusiveGroupSignalError_NeverTrustsItOverGroupIsEmpty(t *testing.T) {
	probe := exec.Command("true") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	agent := helperCommand("spawn-grandchild-then-exit")

	sv := mustLaunch(t, &Supervisor{}, probe, agent)
	line, err := bufio.NewReader(sv.Stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("draining agent Stdout for the descendant's PID: %v", err)
	}
	grandchildPID := parseDescendantPID(t, line)
	t.Cleanup(func() { killAndReap(t, grandchildPID) })
	ensureHandleCleanup(t, sv.agent)

	orig := signalGroupFn
	t.Cleanup(func() { signalGroupFn = orig })
	id := sv.Identity()
	signalGroupFn = func(pgid int, sig syscall.Signal) error {
		if pgid == id.GroupID {
			return syscall.EPERM
		}
		return orig(pgid, sig)
	}

	out := sv.Run(context.Background(), nil)

	if !errors.Is(out.CleanupErr, ErrCleanupUncertain) {
		t.Fatalf("CleanupErr = %v, want ErrCleanupUncertain", out.CleanupErr)
	}
	if processGone(grandchildPID) {
		t.Errorf("descendant %d is gone despite the simulated EPERM never actually sending SIGKILL", grandchildPID)
	}
}

func TestSupervisor_Run_SimulatedStaleIdentityAtKillTime_NeverSignalsAnyone(t *testing.T) {
	probe := exec.Command("true") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	agent := helperCommand("sleep-ignore-term")

	sv := mustLaunch(t, &Supervisor{KillTimeout: 200 * time.Millisecond}, probe, agent)
	ensureHandleCleanup(t, sv.agent)

	// A second, real, unrelated process: proves killAndConfirm never
	// signals anyone, not merely that it skips the (also real) agent.
	unrelated, _ := startReadyHelper(t, "sleep-ignore-term")
	ensureHandleCleanup(t, unrelated)

	orig := readStartTime
	t.Cleanup(func() { readStartTime = orig })
	id := sv.Identity()
	readStartTime = func(pid int) (int64, error) {
		if pid == id.PID {
			// Simulates PID reuse without touching a real process; also
			// makes the background exit-observer report "exited" almost
			// immediately -- not load-bearing, since killAndConfirm runs
			// identically for every Cause.
			return id.StartTime + 1, nil
		}
		return orig(pid)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out := sv.Run(ctx, nil)

	if !errors.Is(out.CleanupErr, ErrStaleIdentity) {
		t.Fatalf("CleanupErr = %v, want ErrStaleIdentity", out.CleanupErr)
	}
	if out.ExitState != nil {
		t.Fatalf("ExitState = %v, want nil: a genuinely still-running process behind a simulated stale identity must never be reported as reaped", out.ExitState)
	}
	if processGone(id.PID) {
		t.Errorf("agent %d was signalled despite a simulated stale identity", id.PID)
	}
	if processGone(unrelated.Identity().PID) {
		t.Errorf("an unrelated process was signalled during the stale-identity check")
	}
}

func TestSupervisor_Run_SimultaneousExitAndCancel_PicksExactlyOneOutcomeSafely(t *testing.T) {
	for i := range 20 {
		probe := exec.Command("true") //nolint:gosec // test-only: fixed args, no attacker-controlled input
		agent := exec.Command("true") //nolint:gosec // test-only: fixed args, no attacker-controlled input

		sv := mustLaunch(t, &Supervisor{}, probe, agent)

		// Canceled before Run even starts: ctx.Done() and the agent's own
		// near-instant exit are both ready almost immediately, a genuine,
		// unforced race between Run's select cases. killAndConfirm must
		// run exactly once either way, whichever wins.
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		out := sv.Run(ctx, nil)

		if out.Cause != "exited" && out.Cause != "canceled" {
			t.Fatalf("iteration %d: Cause = %q, want \"exited\" or \"canceled\"", i, out.Cause)
		}
		if out.CleanupErr != nil {
			t.Fatalf("iteration %d: CleanupErr = %v, want nil", i, out.CleanupErr)
		}
		// Either a clean exit (it finished first) or a kill-induced exit
		// (cancellation won while it was still starting) is legitimate;
		// a nil ExitState (an abandoned reap) is not.
		if out.ExitState == nil {
			t.Fatalf("iteration %d: ExitState = nil, want the leader reaped either way", i)
		}
		if !processGone(sv.Identity().PID) {
			t.Fatalf("iteration %d: agent %d still alive after Run", i, sv.Identity().PID)
		}
	}
}

func TestSupervisor_WaitBounded_DoesNotReap_RunRemainsSoleWaiter(t *testing.T) {
	probe := exec.Command("true") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	agent := helperCommand("sleep-ignore-term")

	sv := mustLaunch(t, &Supervisor{}, probe, agent)
	ensureHandleCleanup(t, sv.agent)

	exited, err := sv.WaitBounded(context.Background(), 50*time.Millisecond)
	if exited || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitBounded = %v, %v; want false, context.DeadlineExceeded", exited, err)
	}

	// WaitBounded's timeout must not have reaped or signalled the agent:
	// Run, started only now, must still be the sole process to reap it.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan RunOutcome, 1)
	go func() { done <- sv.Run(ctx, nil) }()
	cancel()

	out := waitForOutcome(t, done)
	if out.Cause != "canceled" || out.CleanupErr != nil {
		t.Fatalf("Run outcome = %+v, want a clean cancellation cleanup", out)
	}
	if !processGone(sv.Identity().PID) {
		t.Errorf("agent %d still alive after Run's cleanup", sv.Identity().PID)
	}
}

// mustLaunch is Launch for a test expecting it to succeed.
func mustLaunch(t *testing.T, s *Supervisor, probe, agent *exec.Cmd) *Supervised {
	t.Helper()
	sv, err := s.Launch(probe, agent)
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	return sv
}

// waitForOutcome waits for Run's result with a generous bound, so a
// regression that makes Run hang fails the test instead of the whole
// suite.
func waitForOutcome(t *testing.T, done <-chan RunOutcome) RunOutcome {
	t.Helper()
	select {
	case out := <-done:
		return out
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return within 10s")
		return RunOutcome{}
	}
}

// waitUntilGone polls until pid is gone, failing after 5s.
func waitUntilGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !processGone(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("process %d still alive 5s after it was expected to be fully reaped", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
