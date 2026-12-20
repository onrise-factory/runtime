package procs

import (
	"bufio"
	"fmt"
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

// startReadyDescendantInGroup starts a helper in mode as a direct child of
// the test binary itself, joining pgid's already-running process group, and
// blocks until it reports ready. Unlike a helper spawned by another helper
// (e.g. "spawn-grandchild"), this process is never orphaned: the test
// process is its real parent for its whole life, so the returned done
// channel closes as soon as this process actually exits, with no dependency
// on some other, unrelated ancestor process eventually reaping it once it
// is reparented away. That reap latency is outside procs' own control and
// is not part of the grace-period contract a timing test needs to measure.
func startReadyDescendantInGroup(t *testing.T, mode string, pgid int) (*exec.Cmd, <-chan struct{}) {
	t.Helper()
	cmd := helperCommand(mode)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: pgid}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("StdoutPipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting descendant: %v", err)
	}
	if _, err := bufio.NewReader(stdout).ReadString('\n'); err != nil {
		t.Fatalf("waiting for descendant ready signal: %v", err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	return cmd, done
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
	case "sleep-ignore-term":
		signal.Ignore(syscall.SIGTERM)
		_, _ = fmt.Fprintln(os.Stdout, "ready")
		time.Sleep(time.Hour)
		return 0
	case "spawn-grandchild":
		return spawnDescendantAndSleep(nil)
	case "setsid-detach":
		return spawnDescendantAndSleep(&syscall.SysProcAttr{Setsid: true})
	case "join-other-group":
		return joinGroupAndSleep()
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
