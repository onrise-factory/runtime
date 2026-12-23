package procs

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const helperModeEnv = "GO_PROCS_TEST_HELPER"

// targetPgidEnv names the target process group for the "join-other-group"
// helper mode.
const targetPgidEnv = "GO_PROCS_TEST_TARGET_PGID"
const startMarkerEnv = "GO_PROCS_TEST_START_MARKER"

// TestMain intercepts helper-process invocations before the normal test
// suite runs: when helperModeEnv is set, this binary is the re-exec'd child
// a test started via helperCommand, not the top-level test run.
func TestMain(m *testing.M) {
	if mode := os.Getenv(helperModeEnv); mode != "" {
		os.Exit(runHelperMode(mode))
	}
	os.Exit(m.Run())
}

// TestHelperProcess is the entry point helperCommand re-execs into. It does
// nothing under the ordinary test suite: TestMain already handles
// helperModeEnv before m.Run() is reached.
func TestHelperProcess(t *testing.T) {
	t.Skip("helper process entry point; real work happens in TestMain")
}

// helperCommand builds a command that re-execs this test binary in helper
// mode, so process-tree tests exercise a real child without building or
// committing a separate binary.
func helperCommand(mode string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcess$", "--") //nolint:gosec // test-only: fixed args re-exec the test binary itself, no attacker-controlled input
	cmd.Env = append(os.Environ(), helperModeEnv+"="+mode)
	return cmd
}

// startReadyHelper starts a helper in mode and blocks until it reports it
// has finished setting up (e.g. installed a signal handler), so a test that
// immediately signals the process afterward is not racing the helper's own
// startup. It returns the handle and the trimmed ready line, which for
// modes that spawn a descendant also carries that descendant's PID.
func startReadyHelper(t *testing.T, mode string) (*Handle, string) {
	t.Helper()
	cmd := helperCommand(mode)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	h, err := Start(cmd)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("waiting for helper ready signal: %v", err)
	}
	return h, strings.TrimSpace(line)
}

// startReadyHelperJoiningGroup starts a "join-other-group" helper that
// moves itself into targetPgid, blocking until it reports ready (meaning
// the Setpgid call already completed).
func startReadyHelperJoiningGroup(t *testing.T, targetPgid int) *Handle {
	t.Helper()
	cmd := helperCommand("join-other-group")
	cmd.Env = append(cmd.Env, targetPgidEnv+"="+strconv.Itoa(targetPgid))
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	h, err := Start(cmd)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := bufio.NewReader(stdout).ReadString('\n'); err != nil {
		t.Fatalf("waiting for helper ready signal: %v", err)
	}
	return h
}

func runHelperMode(mode string) int {
	switch mode {
	case "mark-start":
		if err := os.WriteFile(os.Getenv(startMarkerEnv), []byte("started"), 0600); err != nil { //nolint:gosec // test-only path set by the parent test under t.TempDir
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "mark-start-wait-exit":
		if err := os.WriteFile(os.Getenv(startMarkerEnv), []byte("started"), 0600); err != nil { //nolint:gosec // test-owned marker path
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "block-until-stdin-eof":
		// No marker write, nothing fallible before the handshake: this
		// mode only blocks on its own stdin, so a caller that holds the
		// write end controls exactly when this process goes away, and
		// it stays alive (Getpgid-observable, no exited-child fallback
		// needed) until the caller closes stdin, then exits cleanly. See
		// TestVerifyLaunchReplaySafe_DrainProofFencesCrossedAuthorizationLaunch
		// and launchFencedWithAgent's "waitability-child-fast" ->
		// "block-until-stdin-eof" substitution, both of which need an
		// agent still alive while LaunchFenced captures its process
		// group, not racing that capture against an immediate exit.
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "mark-start-sleep":
		if err := os.WriteFile(os.Getenv(startMarkerEnv), []byte("started"), 0600); err != nil { //nolint:gosec // test-owned marker path
			return 1
		}
		signal.Ignore(syscall.SIGTERM)
		_, _ = fmt.Fprintln(os.Stdout, "ready")
		time.Sleep(time.Hour)
		return 0
	case "launch-ignored-parent":
		signal.Ignore(syscall.SIGCHLD)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		h, err := Launch(ctx, helperCommand("waitability-child-fast"), helperCommand("waitability-child-delay"))
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer h.Close()
		code, err := h.Wait(ctx)
		if err != nil || code != 0 {
			fmt.Fprintf(os.Stderr, "wait=%d error=%v\n", code, err)
			return 1
		}
		_, _ = fmt.Fprintln(os.Stdout, "waited")
		return 0
	case "waitability-probe", "waitability-uncertain", "waitability-inherit", "waitability-ignore", "waitability-child-fast", "waitability-child-delay":
		return runWaitabilityHelper(mode)
	case "sleep-ignore-term":
		signal.Ignore(syscall.SIGTERM)
		_, _ = fmt.Fprintln(os.Stdout, "ready")
		time.Sleep(time.Hour)
		return 0
	case "sleep-ignore-term-signal-ready":
		signal.Ignore(syscall.SIGTERM)
		ready := os.NewFile(3, "ready-signal")
		_, _ = ready.Write([]byte{1})
		_ = ready.Close()
		time.Sleep(time.Hour)
		return 0
	case "spawn-grandchild":
		return spawnDescendantAndSleep(nil)
	case "spawn-grandchild-then-exit":
		return spawnDescendantInheritingStdoutThenExit()
	case "setsid-detach":
		return spawnDescendantAndSleep(&syscall.SysProcAttr{Setsid: true})
	case "join-other-group":
		return joinGroupAndSleep()
	case "adopt-scenario":
		return runAdoptionScenario()
	case "drain-proof-scenario":
		return runDrainProofScenario()
	case "drain-proof-launcher":
		return runDrainProofLauncher()
	case "drain-proof-client":
		return runDrainProofClient()
	default:
		fmt.Fprintf(os.Stderr, "procs test helper: unknown mode %q\n", mode)
		return 1
	}
}

// spawnDescendantAndSleep starts a sleep-ignore-term descendant with attr
// (nil keeps the parent's process group; Setsid detaches it into its own
// session), waits for that descendant to report ready, then reports this
// process's own readiness together with the descendant's PID, and sleeps.
func spawnDescendantAndSleep(attr *syscall.SysProcAttr) int {
	descendant := helperCommand("sleep-ignore-term")
	descendant.SysProcAttr = attr

	stdout, err := descendant.StdoutPipe()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := descendant.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if _, err := bufio.NewReader(stdout).ReadString('\n'); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	_, _ = fmt.Fprintf(os.Stdout, "ready %d\n", descendant.Process.Pid)
	time.Sleep(time.Hour)
	return 0
}

// spawnDescendantInheritingStdoutThenExit starts a descendant that
// explicitly inherits this process's own stdout (the launch-level
// pipe, not a private one), so it stays in this leader's process group
// and keeps that pipe's write end open after the leader is gone,
// simulating a real owned descendant surviving its leader while still
// holding the agent's output open.
//
// The leader only reports readiness, and only exits, once the
// descendant has itself proved it reached the point of holding that
// inherited fd open: a private pipe (fd 3 in the descendant, closed
// here once started) that the descendant writes to and the leader
// reads from with a deadline, never a sleep. Without this, the leader
// can exit -- and be observed as exited -- before the descendant has
// actually started running, racing the launch parent's own cleanup
// into killing it before it ever opens anything.
func spawnDescendantInheritingStdoutThenExit() int {
	readyR, readyW, err := os.Pipe()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	descendant := helperCommand("sleep-ignore-term-signal-ready")
	descendant.Stdout = os.Stdout
	descendant.ExtraFiles = []*os.File{readyW}
	if err := descendant.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	_ = readyW.Close()
	_ = readyR.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := readyR.Read(make([]byte, 1)); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	_ = readyR.Close()
	_, _ = fmt.Fprintf(os.Stdout, "ready %d\n", descendant.Process.Pid)
	return 0
}

// joinGroupAndSleep joins the process group named by targetPgidEnv (a
// group that must already exist in this process's session), so a test can
// construct a live process whose current process group no longer equals
// its own PID. It only runs for TestStopIdentity_RefusesPIDNoLongerLeadingItsGroup.
func joinGroupAndSleep() int {
	signal.Ignore(syscall.SIGTERM)

	targetPgid, err := strconv.Atoi(os.Getenv(targetPgidEnv))
	if err != nil {
		fmt.Fprintf(os.Stderr, "parsing %s: %v\n", targetPgidEnv, err)
		return 1
	}
	if err := syscall.Setpgid(0, targetPgid); err != nil {
		fmt.Fprintf(os.Stderr, "Setpgid: %v\n", err)
		return 1
	}

	_, _ = fmt.Fprintln(os.Stdout, "ready")
	time.Sleep(time.Hour)
	return 0
}

// startZombieProcess starts a process, waits for it to exit and become an
// unreaped zombie (still signalable -- kill(pid, 0) and kill(-pgid, 0)
// both still succeed for it -- but not alive), and returns its group id
// along with a reap func the caller must call to avoid leaking the
// zombie into the rest of the run.
func startZombieProcess(t *testing.T) (pgid int, reap func()) {
	t.Helper()
	cmd := exec.Command("true") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	h, err := Start(cmd)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	pid := h.Identity().PID

	deadline := time.Now().Add(5 * time.Second)
	for {
		zombie, zerr := isZombie(pid)
		if zerr == nil && zombie {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("process %d never became a zombie", pid)
		}
		time.Sleep(time.Millisecond)
	}

	return h.Identity().GroupID, func() { _, _ = h.Wait() }
}

// runAdoptionScenario is the real, in-process regression for the
// Setsid-grandchild-escapes-cleanup bug: it launches a real agent
// ("setsid-detach") that detaches a real grandchild via setsid(2),
// kills the leader through the normal Run/stop path, and reports via a
// single "RESULT=" line whether the grandchild was actually cleaned
// up -- checked by rawProcState, a parse independent of every
// scanning/pidfd helper this package's own cleanup code uses, which
// explicitly distinguishes gone, zombie (reaping never finished) and
// genuinely alive (never signalled), rather than collapsing the last
// two into one "still there" signal. Intended to run only inside its
// own throwaway PID namespace: see the namespaced test that re-execs
// into this mode.
func runAdoptionScenario() int {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	h, err := Launch(ctx, helperCommand("waitability-child-fast"), helperCommand("setsid-detach"))
	if err != nil {
		fmt.Println("RESULT=launch-error:", err)
		return 1
	}
	defer h.Close()

	line, err := bufio.NewReader(h.Stdout).ReadString('\n')
	if err != nil {
		fmt.Println("RESULT=stdout-error:", err)
		return 1
	}
	grandchildPID := parseDescendantPIDOrZero(line)
	if grandchildPID == 0 {
		fmt.Println("RESULT=parse-error:", line)
		return 1
	}

	runCtx, runCancel := context.WithCancel(context.Background())
	runCancel()
	out := h.Run(runCtx, nil)
	if out.Cause != "canceled" {
		fmt.Println("RESULT=wrong-cause:", out.Cause)
		return 1
	}
	if out.CleanupErr != nil {
		fmt.Println("RESULT=cleanup-error:", out.CleanupErr)
		return 1
	}

	exists, state, err := rawProcState(grandchildPID)
	if err != nil {
		fmt.Printf("RESULT=state-check-error pid=%d err=%v\n", grandchildPID, err)
		return 1
	}
	if exists {
		if state == "Z" || state == "X" {
			fmt.Printf("RESULT=grandchild-zombie-unreaped pid=%d state=%s\n", grandchildPID, state)
		} else {
			fmt.Printf("RESULT=grandchild-still-alive pid=%d state=%s\n", grandchildPID, state)
		}
		return 1
	}

	fmt.Println("RESULT=ok")
	return 0
}

// parseDescendantPIDOrZero parses the "ready <pid>" line a helper mode
// that spawns a descendant reports, returning 0 on any parse failure
// instead of taking down the whole scenario on a t.Fatalf this process
// has no *testing.T to call.
func parseDescendantPIDOrZero(line string) int {
	var pid int
	if _, err := fmt.Sscanf(line, "ready %d\n", &pid); err != nil {
		return 0
	}
	return pid
}

// rawProcState reads /proc/<pid>/stat directly -- its own small parse,
// deliberately independent of this package's readProcStat -- and
// reports whether pid currently exists at all and, if so, its state
// (proc(5) field 3): "Z"/"X" for a zombie still waiting to be reaped,
// anything else for a genuinely running process. A nonexistent pid is
// exists=false with no error, the only way this ever counts as
// actually cleaned up.
func rawProcState(pid int) (exists bool, state string, err error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)) //nolint:gosec // test-only: pid is this scenario's own grandchild, not attacker-controlled
	if err != nil {
		if os.IsNotExist(err) {
			return false, "", nil
		}
		return false, "", err
	}
	closeParen := bytes.LastIndexByte(data, ')')
	if closeParen < 0 {
		return true, "", fmt.Errorf("unexpected /proc/%d/stat format", pid)
	}
	fields := bytes.Fields(data[closeParen+1:])
	if len(fields) == 0 {
		return true, "", fmt.Errorf("/proc/%d/stat has no state field", pid)
	}
	return true, string(fields[0]), nil
}
