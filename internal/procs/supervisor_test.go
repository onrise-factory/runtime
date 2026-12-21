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

	sv, err := (&Supervisor{}).Launch(probe, agent)
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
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
	probe := exec.Command("false") //nolint:gosec // test-only: fixed args, no attacker-controlled input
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

func TestSupervisor_Launch_ProbeTimeout_KillsProbeAndNeverStartsAgent(t *testing.T) {
	probe := exec.Command("sleep", "30") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	agent := exec.Command("sleep", "30") //nolint:gosec // test-only: fixed args, no attacker-controlled input

	sv, err := (&Supervisor{ProbeTimeout: 50 * time.Millisecond}).Launch(probe, agent)
	if sv != nil {
		t.Fatalf("Launch returned a non-nil Supervised for a hung probe")
	}
	if !errors.Is(err, ErrProbeTimedOut) {
		t.Fatalf("Launch err = %v, want ErrProbeTimedOut", err)
	}
	if agent.Process != nil {
		t.Fatalf("agent was started despite the probe timing out")
	}
	waitUntilGone(t, probe.Process.Pid)
}

func TestSupervisor_Launch_SigchldIgnored_FailsClosedWithoutStartingAgent(t *testing.T) {
	out, err := helperCommand("supervisor-sigchld-ignored").CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "auto-reap detected, agent never started" {
		t.Fatalf("helper: output %q, error %v", out, err)
	}
}

// runSupervisorSigchldIgnoredHelper runs inside a re-exec'd helper process
// (see helper_test.go's runHelperMode) with SIGCHLD ignored for the whole
// process -- the one way to put a REAL process into the auto-reap state
// ErrProbeAutoReaped exists to catch, since signal disposition is
// process-wide and cannot be scoped to a single call from the test binary
// itself.
func runSupervisorSigchldIgnoredHelper() int {
	signal.Ignore(syscall.SIGCHLD)

	// A brief delay before the probe exits, not an instant one: it leaves
	// a window for ObserveChildExit to register its observation before
	// the kernel auto-reaps the probe, the same race waitability_test.go's
	// "waitability-ignore" case avoids by not using an instantly-exiting
	// child.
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

	sv, err := (&Supervisor{}).Launch(probe, agent)
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}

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
		t.Fatalf("CleanupErr = %v, want nil (agent exited on its own; nothing to clean up)", out.CleanupErr)
	}
}

func TestSupervisor_Run_ContextCanceled_KillsAgent(t *testing.T) {
	probe := exec.Command("true") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	agent := helperCommand("sleep-ignore-term")

	sv, err := (&Supervisor{}).Launch(probe, agent)
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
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

	sv, err := (&Supervisor{}).Launch(probe, agent)
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}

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

func TestSupervisor_Run_SimulatedStaleIdentityAtKillTime_NeverSignalsAnyone(t *testing.T) {
	probe := exec.Command("true") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	agent := helperCommand("sleep-ignore-term")

	sv, err := (&Supervisor{}).Launch(probe, agent)
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	ensureHandleCleanup(t, sv.agent)

	// A second, real, unrelated process: proves killAndConfirm never
	// signals anyone, not merely that it skips the (also real) agent.
	unrelated, _ := startReadyHelper(t, "sleep-ignore-term")
	ensureHandleCleanup(t, unrelated)

	orig := DefaultLookup
	t.Cleanup(func() { DefaultLookup = orig })
	id := sv.Identity()
	DefaultLookup = func(pid int) (Identity, error) {
		if pid == id.PID {
			// Simulate the identity no longer matching -- e.g. the PID
			// was reused -- without ever touching a real process.
			return Identity{PID: pid, StartTime: id.StartTime + 1, GroupID: id.GroupID}, nil
		}
		return orig(pid)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan RunOutcome, 1)
	go func() { done <- sv.Run(ctx, nil) }()
	cancel()

	out := waitForOutcome(t, done)
	if out.Cause != "canceled" {
		t.Fatalf("Cause = %q, want %q", out.Cause, "canceled")
	}
	if !errors.Is(out.CleanupErr, ErrStaleIdentity) {
		t.Fatalf("CleanupErr = %v, want ErrStaleIdentity", out.CleanupErr)
	}
	if out.ExitState != nil {
		t.Fatalf("ExitState = %v, want nil: a stale identity must never be reaped as if resolved", out.ExitState)
	}
	if processGone(id.PID) {
		t.Errorf("agent %d was signalled despite a simulated stale identity", id.PID)
	}
	if processGone(unrelated.Identity().PID) {
		t.Errorf("an unrelated process was signalled during the stale-identity check")
	}
}

func TestSupervisor_WaitBounded_DoesNotReap_RunRemainsSoleWaiter(t *testing.T) {
	probe := exec.Command("true") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	agent := helperCommand("sleep-ignore-term")

	sv, err := (&Supervisor{}).Launch(probe, agent)
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	ensureHandleCleanup(t, sv.agent)

	exited, err := sv.WaitBounded(context.Background(), 50*time.Millisecond)
	if exited || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitBounded = %v, %v; want false, context.DeadlineExceeded", exited, err)
	}

	// WaitBounded's own timeout must not have reaped, signalled, or
	// otherwise disturbed the agent: Run, started only now, must still be
	// the one and only process that ever reaps it.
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

// waitUntilGone polls until pid is gone (processGone), failing the test
// if it is still alive after 5s.
func waitUntilGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !processGone(pid) {
		if time.Now().After(deadline) {
			t.Fatalf("process %d still alive 5s after the probe gate should have killed it", pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
