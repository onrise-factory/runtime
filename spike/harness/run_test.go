package harness

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

var (
	testRecoveryBinary string
	testAgentBinary    string
	testGitHubBinary   string
)

// TestMain builds the three real binaries this package's orchestration
// tests drive as separate OS processes (never in-process fakes): the
// recovery binary itself (child mode is what cmd/recovery/main.go adds in
// this slice), fakeagent and fakegithub. Building once here, rather than
// per test, keeps the suite fast.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "harness-run-test-bin-")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	testRecoveryBinary, err = BuildBinary("github.com/onrise-factory/runtime/spike/cmd/recovery", dir)
	if err != nil {
		panic(err)
	}
	testAgentBinary, err = BuildBinary("github.com/onrise-factory/runtime/internal/testkit/fakeagent/cmd/fakeagent", dir)
	if err != nil {
		panic(err)
	}
	testGitHubBinary, err = BuildBinary("github.com/onrise-factory/runtime/internal/testkit/fakegithub/cmd/fakegithub", dir)
	if err != nil {
		panic(err)
	}

	os.Exit(m.Run())
}

func testParams(engine string, seed int64) RunParams {
	return RunParams{
		Engine:        engine,
		Seed:          seed,
		Binary:        testRecoveryBinary,
		AgentBinary:   testAgentBinary,
		GitHubBinary:  testGitHubBinary,
		EngineVersion: engine,
		Commit:        "test",
	}
}

func assertAllFiveInvariantsPresent(t *testing.T, rec RunRecord) {
	t.Helper()
	for _, inv := range []string{"I1", "I2", "I3", "I4", "I5"} {
		if _, ok := rec.InvariantResults[inv]; !ok {
			t.Errorf("record for iteration %d missing invariant result %q", rec.Iteration, inv)
		}
	}
}

// TestRun_CorrectStub_AllKillPoints_ThreeIterations_AllPass is Run's
// central positive case (AC11): the correct "stub" engine, 3 iterations
// at every one of K1..K7 (21 runs total), every one restarted and passing
// all five invariants.
func TestRun_CorrectStub_AllKillPoints_ThreeIterations_AllPass(t *testing.T) {
	p := testParams("stub", 1)
	p.Iterations = 3

	results, err := Run(context.Background(), p)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	for _, kp := range killPointOrder {
		kpr, ok := results.KillPoints[kp]
		if !ok {
			t.Fatalf("results missing kill point %s", kp)
		}
		if kpr.Runs != 3 {
			t.Errorf("%s: Runs = %d, want 3", kp, kpr.Runs)
		}
		if kpr.Failures != 0 {
			t.Errorf("%s: Failures = %d, want 0 (records: %+v)", kp, kpr.Failures, kpr.Records)
		}
		for _, rec := range kpr.Records {
			if !rec.Pass {
				t.Errorf("%s iteration %d: Pass = false, detail = %q", kp, rec.Iteration, rec.Detail)
			}
			if !rec.Restarted {
				t.Errorf("%s iteration %d: Restarted = false, want true", kp, rec.Iteration)
			}
			if rec.RestartLatencyMS < 0 {
				t.Errorf("%s iteration %d: RestartLatencyMS = %d, want >= 0", kp, rec.Iteration, rec.RestartLatencyMS)
			}
			assertAllFiveInvariantsPresent(t, rec)
		}
	}
}

func TestRun_MissingMarker_K4_ReportsI1Failure(t *testing.T) {
	p := testParams("stub-missing-marker", 2)
	p.Iterations = 1

	rec, err := RunOne(context.Background(), p, "K4", 1)
	if err != nil {
		t.Fatalf("RunOne: %v", err)
	}
	if rec.Pass {
		t.Fatalf("Pass = true, want false (stub-missing-marker must fail I1 at K4)")
	}
	if rec.FailedInvariant != "I1" {
		t.Errorf("FailedInvariant = %q, want I1 (detail: %q)", rec.FailedInvariant, rec.Detail)
	}
	if !rec.Restarted {
		t.Errorf("Restarted = false, want true")
	}
	assertAllFiveInvariantsPresent(t, *rec)
}

func TestRun_DoubleApproval_K6_ReportsI3Failure(t *testing.T) {
	p := testParams("stub-double-approval", 3)
	p.Iterations = 1

	rec, err := RunOne(context.Background(), p, "K6", 1)
	if err != nil {
		t.Fatalf("RunOne: %v", err)
	}
	if rec.Pass {
		t.Fatalf("Pass = true, want false (stub-double-approval must fail I3 at K6)")
	}
	if rec.FailedInvariant != "I3" {
		t.Errorf("FailedInvariant = %q, want I3 (detail: %q)", rec.FailedInvariant, rec.Detail)
	}
	assertAllFiveInvariantsPresent(t, *rec)
}

func TestRun_LeakedChild_K2_ReportsI5Failure(t *testing.T) {
	p := testParams("stub-leaked-child", 4)
	p.Iterations = 1

	rec, err := RunOne(context.Background(), p, "K2", 1)
	if err != nil {
		t.Fatalf("RunOne: %v", err)
	}
	if rec.Pass {
		t.Fatalf("Pass = true, want false (stub-leaked-child must fail I5 at K2)")
	}
	if rec.FailedInvariant != "I5" {
		t.Errorf("FailedInvariant = %q, want I5 (detail: %q)", rec.FailedInvariant, rec.Detail)
	}
	assertAllFiveInvariantsPresent(t, *rec)
}

// TestRun_KillLatency_UnderTwoHundredMillis is AC2: the gap between the
// parent observing the target kill-point announcement and the killed
// process being fully reaped (killAt to killConfirmedAt, exactly what
// verification.md's AC2 row names: "Scan()-return to cmd.Wait()-return")
// must be small, with no sleep deciding when the kill is sent -- the
// rendezvous (fd 3 announce, blocked on fd 4's ack) is what makes this
// provable rather than approximate. Calls runChildKilledAt directly
// (the actual kill path), not the whole attempt (restart, invariant
// checks): a 5s allowance around all of that, as the previous version of
// this test used, would pass even if the kill itself took 4 seconds.
func TestRun_KillLatency_UnderTwoHundredMillis(t *testing.T) {
	home := t.TempDir()
	worktree := filepath.Join(home, "worktree")
	if err := os.MkdirAll(worktree, 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	addr, _, stopGitHub, err := startFakeGitHub(context.Background(), testGitHubBinary, home)
	if err != nil {
		t.Fatalf("startFakeGitHub: %v", err)
	}
	defer stopGitHub()

	f := childFlags{
		engine:      "stub",
		home:        home,
		worktree:    worktree,
		githubAddr:  addr,
		agentBinary: testAgentBinary,
		action:      "start",
		runID:       "run-latency",
		step:        "K3",
		attemptID:   "attempt-latency",
	}

	killAt, killConfirmedAt, err := runChildKilledAt(context.Background(), testRecoveryBinary, f, "K3")
	if err != nil {
		t.Fatalf("runChildKilledAt: %v", err)
	}
	gap := killConfirmedAt.Sub(killAt)
	if gap > 200*time.Millisecond {
		t.Errorf("kill-to-reaped gap = %s, want under 200ms", gap)
	}
	_ = KillLeftoverProcesses(ProcsPath(home), 5*time.Second)
}

// TestKillChildAndWait_GarbledAnnouncementWithChildBlocked_ReturnsPromptlyNoLeak
// is the regression for the hang runChildKilledAt/runChildToCompletion
// used to risk: a failed read of the announcement stream (a garbled
// line, here) abandons the fd-3/fd-4 rendezvous while the child may
// still be blocked reading its own ack channel (fd 4) for an Ack this
// process has now given up sending. This test's fake child
// deliberately never gives up on that read even once fd 4 is closed
// (EOF) -- unlike a well-behaved runtime, it keeps retrying forever --
// specifically to prove killChildAndWait does not depend on the child
// noticing EOF and exiting on its own: only a real SIGKILL of its
// process group can end it. A raw shell child, not the real recovery
// binary, since no real engine ever writes anything but valid JSON to
// fd 3.
func TestKillChildAndWait_GarbledAnnouncementWithChildBlocked_ReturnsPromptlyNoLeak(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", `
echo 'not valid json' >&3
while true; do
  if read -r _byte <&4; then
    exit 0
  fi
done
`)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	ap, err := StartAnnouncingProcess(cmd)
	if err != nil {
		t.Fatalf("StartAnnouncingProcess: %v", err)
	}
	pid := ap.Cmd.Process.Pid

	if _, _, err := ap.Events.Next(); err == nil {
		t.Fatalf("Events.Next() = nil error, want a JSON parse error for the garbled line")
	}

	start := time.Now()
	killChildAndWait(ap)
	elapsed := time.Since(start)
	if elapsed > 2*time.Second {
		t.Errorf("killChildAndWait took %s, want well under 2s -- it must never wait on ap.Wait() alone to end a child stuck ignoring EOF on its ack read", elapsed)
	}
	if ProcessGroupAlive(pid) {
		t.Errorf("process group %d (the fake child) is still alive after killChildAndWait -- leaked", pid)
	}
}

// TestRunRestartTrackingStatus_ExitsZeroWithoutStatus_FailsI4 is the
// regression for the synthesized "succeeded" status
// runRestartTrackingStatus used to inject once its child exited cleanly
// (exit 0), regardless of whether that child had ever actually reported
// a real status on fd 3. A restarted runtime that exits 0 without ever
// announcing a recovered status (running, waiting_approval, or a
// terminal state) has not demonstrated recovery, whatever its own exit
// code claims -- I4 exists specifically so that silent, unconfirmed
// "success" like this fails rather than passes. Uses a one-line shell
// script as the "restarted runtime" so the exit code is controlled
// directly, with no stub Engine variant needed.
func TestRunRestartTrackingStatus_ExitsZeroWithoutStatus_FailsI4(t *testing.T) {
	scriptPath := filepath.Join(t.TempDir(), "exits-silently.sh")
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil { //nolint:gosec // test-only helper script, not production state
		t.Fatalf("WriteFile: %v", err)
	}

	f := childFlags{engine: "stub", action: "resume", runID: "r", step: "K3", attemptID: "a"}
	killAt := time.Now()
	latencyMS, i4ok, i4detail, err := runRestartTrackingStatus(context.Background(), scriptPath, f, killAt, 300*time.Millisecond)
	if err != nil {
		t.Fatalf("runRestartTrackingStatus: %v", err)
	}
	if i4ok {
		t.Errorf("i4ok = true, want false: a restart that exits 0 without ever reporting a status must not pass I4 (detail: %q)", i4detail)
	}
	if i4detail == "" {
		t.Error("i4detail = \"\", want a non-empty explanation of why I4 failed")
	}
	if latencyMS != 0 {
		t.Errorf("latencyMS = %d, want 0: latency must come only from a real reported status, never synthesized from the exit", latencyMS)
	}
}

// TestBoundedBuffer_DiscardsPastLimit_KeepsPrefix is a pure, isolated
// (no process, no signal) test of boundedBuffer's own discard behavior:
// capturing a child's stderr for diagnostics must never grow unbounded
// from a process this package does not control the output of.
func TestBoundedBuffer_DiscardsPastLimit_KeepsPrefix(t *testing.T) {
	b := &boundedBuffer{limit: 5}
	n, err := b.Write([]byte("hello world"))
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if n != len("hello world") {
		t.Errorf("Write returned n=%d, want %d (io.Writer must report every byte accepted even when it discards the data)", n, len("hello world"))
	}
	if got := b.String(); got != "hello" {
		t.Errorf("String() = %q, want %q", got, "hello")
	}
}

func TestStderrSuffix_EmptyBufferYieldsEmptyString(t *testing.T) {
	if got := stderrSuffix(&boundedBuffer{limit: 64}); got != "" {
		t.Errorf("stderrSuffix(empty) = %q, want \"\" so a failure with no captured stderr reads exactly as before this diagnostic existed", got)
	}
}

// TestNewAnnouncingChild_CapturesStderr_ReportedOnFailure is the
// regression for spike/cmd/recovery's own runChild comment ("the
// parent's captured stderr") that was never actually true: startChild
// left cmd.Stderr unset, so a runtime-under-test child's one-line
// "recovery: ..."/"engine-harness: ..." diagnostic on failure -- the
// only clue to why it failed -- was silently discarded, leaving CI
// failures like "child (action start) failed: exit status 1" with
// nothing to trace. Uses a plain shell script, not a real harness
// child, so this is a fixture rather than a live kill-point run.
func TestNewAnnouncingChild_CapturesStderr_ReportedOnFailure(t *testing.T) {
	ap, stderr, err := newAnnouncingChild(context.Background(), "/bin/sh", []string{"-c", "echo boom-diagnostic 1>&2; exit 7"})
	if err != nil {
		t.Fatalf("newAnnouncingChild: %v", err)
	}
	// The script never writes to fd 3, so it closes the moment the
	// process exits; draining to EOF here mirrors what every real
	// caller (runChildKilledAt, runChildToCompletion,
	// runRestartTrackingStatus) does before calling Wait.
	for {
		_, ok, err := ap.Events.Next()
		if err != nil {
			t.Fatalf("reading announcements: %v", err)
		}
		if !ok {
			break
		}
	}
	if err := ap.Wait(); err == nil {
		t.Fatal("ap.Wait() = nil, want the script's exit status 7")
	}
	if got := stderr.String(); got != "boom-diagnostic" {
		t.Errorf("stderr.String() = %q, want %q: newAnnouncingChild must capture the child's stderr for diagnosis", got, "boom-diagnostic")
	}
}

// TestRunChildToCompletion_UnknownEngine_ErrorIncludesChildStderr is an
// end-to-end regression (the real recovery binary, not a shell script)
// for the same gap: a child that fails before ever announcing a kill
// point (e.g. an unrecognized -engine flag) used to surface only
// "child (action start) failed: exit status 2", discarding the
// "recovery: unknown engine ..." line the child actually printed.
func TestRunChildToCompletion_UnknownEngine_ErrorIncludesChildStderr(t *testing.T) {
	home := t.TempDir()
	f := childFlags{
		engine:      "no-such-engine",
		home:        home,
		worktree:    filepath.Join(home, "worktree"),
		githubAddr:  "http://127.0.0.1:0",
		agentBinary: testAgentBinary,
		action:      "start",
		runID:       "r1",
		step:        "K1",
		attemptID:   "a1",
	}
	err := runChildToCompletion(context.Background(), testRecoveryBinary, f)
	if err == nil {
		t.Fatal("runChildToCompletion with an unknown engine = nil error, want a failure")
	}
	if !strings.Contains(err.Error(), "unknown engine") {
		t.Errorf("runChildToCompletion error = %q, want it to include the child's own \"unknown engine\" stderr diagnostic", err.Error())
	}
}

func TestDeriveSeed_SameTripleReproducesSameSeed(t *testing.T) {
	a := deriveSeed(42, "K3", 7)
	b := deriveSeed(42, "K3", 7)
	if a != b {
		t.Errorf("deriveSeed not deterministic: %d != %d", a, b)
	}
	c := deriveSeed(42, "K3", 8)
	if a == c {
		t.Errorf("deriveSeed(seed, K3, 7) == deriveSeed(seed, K3, 8) = %d, want different derived seeds", a)
	}
}

func TestBuildBinary_BuildsARunnableBinary(t *testing.T) {
	dir := t.TempDir()
	path, err := BuildBinary("github.com/onrise-factory/runtime/internal/testkit/fakeagent/cmd/fakeagent", dir)
	if err != nil {
		t.Fatalf("BuildBinary: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("Stat(%s): %v", path, err)
	}
	if filepath.Dir(path) != dir {
		t.Errorf("BuildBinary placed the binary in %s, want %s", filepath.Dir(path), dir)
	}
}
