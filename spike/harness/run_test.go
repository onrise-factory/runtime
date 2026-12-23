package harness

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	coreengine "github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/procs"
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

func TestCleanupAttemptHome_UnverifiedProcessPreservesIdentityRecord(t *testing.T) {
	home := t.TempDir()
	data := []byte(fmt.Sprintf(`[{"pid":%d,"role":"agent","start_time":1}]`, os.Getpid()))
	if err := os.WriteFile(ProcsPath(home), data, 0o600); err != nil {
		t.Fatal(err)
	}
	previousSignal := signalPID
	signalPID = func(int, syscall.Signal) error { t.Fatal("unverified process was signalled"); return nil }
	t.Cleanup(func() { signalPID = previousSignal })
	if err := cleanupAttemptHome(home); err == nil {
		t.Fatal("unverified cleanup returned success")
	}
	if _, err := os.Stat(ProcsPath(home)); err != nil {
		t.Fatalf("cleanup removed the identity record: %v", err)
	}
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
	killChildAndWait(ap, nil)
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
	latencyMS, i4ok, i4detail, _, err := runRestartTrackingStatus(context.Background(), scriptPath, f, killAt, 300*time.Millisecond)
	if err != nil {
		t.Fatalf("runRestartTrackingStatus: %v", err)
	}
	if i4ok {
		t.Errorf("i4ok = true, want false: a restart that exits 0 without ever reporting a status must not pass I4 (detail: %q)", i4detail)
	}
	if i4detail == "" {
		t.Error("i4detail = \"\", want a non-empty explanation of why I4 failed")
	}
	// The review regression: a restart that exits 0 silently (waitErr ==
	// nil) used to be reported identically to one still genuinely
	// in-flight when the timeout fires, because the exit outcome was only
	// folded into the detail on a non-nil waitErr. That silent-success
	// case is exactly the one this test drives, so the detail must say so.
	if !strings.Contains(i4detail, "exited") {
		t.Errorf("i4detail = %q, want it to record that the child exited (status 0, no error) even though it never reported a status", i4detail)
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

// closedDone returns an already-closed channel, for a capturedStderr
// test fixture whose drain is meant to read as already finished.
func closedDone() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

func TestStderrSuffix_EmptyBufferYieldsEmptyString(t *testing.T) {
	stderr := &capturedStderr{buf: &boundedBuffer{limit: 64}, done: closedDone()}
	if got := stderrSuffix(stderr); got != "" {
		t.Errorf("stderrSuffix(empty) = %q, want \"\" so a failure with no captured stderr reads exactly as before this diagnostic existed", got)
	}
}

// TestClassifyChildStderr_KnownStaticLine_ClassifiedExactly is the
// positive case for a diagnostic with no dynamic suffix at all: it must
// still classify to its fixed label.
func TestClassifyChildStderr_KnownStaticLine_ClassifiedExactly(t *testing.T) {
	got := classifyChildStderr("recovery: child mode must be started by the parent process, not invoked directly\n")
	want := "recovery: child mode invoked directly"
	if got != want {
		t.Errorf("classifyChildStderr(...) = %q, want %q", got, want)
	}
}

// TestClassifyChildStderr_KnownPrefix_NeverEchoesDynamicSuffix is the
// regression for the actual review blocker: classifyChildStderr used to
// return a recognized line verbatim once it matched an allowed prefix
// and was printable ASCII, but the dynamic suffix a real diagnostic
// carries after that prefix -- an engine or action name, or (worst
// case) an arbitrary error from a real Engine's Start/Resume/Approve/
// Cancel -- is not under this package's control and can itself be a
// secret, a path, or merely look like one. A matched prefix must yield
// only its fixed label, the dynamic suffix never any part of it.
func TestClassifyChildStderr_KnownPrefix_NeverEchoesDynamicSuffix(t *testing.T) {
	cases := []struct {
		name string
		line string
		want string
	}{
		{"unknown engine", `recovery: unknown engine "sk-super-secret-token/etc/passwd"` + "\n", "recovery: unknown engine"},
		{"unknown action", `recovery: unknown action "../../.ssh/id_rsa"` + "\n", "recovery: unknown action"},
		{"action failed", `recovery: action "start" on engine "stub" failed: open /home/user/.ssh/id_rsa: API_KEY=sk-secret: permission denied` + "\n", "recovery: action failed"},
		{"engine-harness unknown engine", `engine-harness: unknown engine "sk-super-secret-token"` + "\n", "engine-harness: unknown engine"},
		{"engine-harness action failed", `engine-harness: action "resume" on engine "stub" failed: /etc/shadow leaked` + "\n", "engine-harness: action failed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := classifyChildStderr(c.line)
			if got != c.want {
				t.Errorf("classifyChildStderr(%q) = %q, want %q", c.line, got, c.want)
			}
			if strings.Contains(got, "secret") || strings.Contains(got, "passwd") || strings.Contains(got, "shadow") || strings.Contains(got, "id_rsa") {
				t.Errorf("classifyChildStderr(%q) = %q, leaked part of the dynamic suffix", c.line, got)
			}
		})
	}
}

// TestClassifyChildStderr_TruncatedAfterValidPrefix_StillNeverLeaks
// covers the bounded-capture interaction the review called out:
// boundedBuffer can cut a line off mid-secret. Whether the cut lands
// inside the dynamic suffix (prefix still intact: still classifies, and
// the truncated secret fragment still never appears) or inside the
// static prefix itself (prefix incomplete: HasPrefix correctly no
// longer matches, falling back to the generic byte-count diagnostic),
// no fragment of the secret ever surfaces either way.
func TestClassifyChildStderr_TruncatedAfterValidPrefix_StillNeverLeaks(t *testing.T) {
	full := `recovery: unknown engine "sk-super-secret-leaked-token"` + "\n"
	for cut := 1; cut < len(full); cut++ {
		truncated := full[:cut]
		got := classifyChildStderr(truncated)
		if strings.Contains(got, "secret") || strings.Contains(got, "leaked") || strings.Contains(got, "token") {
			t.Fatalf("classifyChildStderr(%q) = %q, leaked a fragment of the truncated secret", truncated, got)
		}
	}
}

// TestClassifyChildStderr_UnrecognizedOutput_NeverEchoesRawBytes covers
// output that is not one of this package's own known diagnostics at
// all -- the real agent process or command a runtime-under-test child
// launched wrote it, which can include secrets, filesystem paths, or
// terminal control sequences. None of that may be reproduced, even
// bounded, in a harness-level error or CI log; only a byte count may.
func TestClassifyChildStderr_UnrecognizedOutput_NeverEchoesRawBytes(t *testing.T) {
	secret := "API_KEY=sk-super-secret-token at /home/user/.ssh/id_rsa" //nolint:gosec // fixture text standing in for a leaked secret, not a real credential
	got := classifyChildStderr(secret)
	if strings.Contains(got, "sk-super-secret-token") || strings.Contains(got, "id_rsa") {
		t.Fatalf("classifyChildStderr(%q) = %q, want the raw unrecognized bytes never echoed", secret, got)
	}
	if want := fmt.Sprintf("%d", len(secret)); !strings.Contains(got, want) {
		t.Errorf("classifyChildStderr(%q) = %q, want a byte count (%s) for unclassified output, not its content", secret, got, want)
	}
}

// TestClassifyChildStderr_PrefixLookalike_DoesNotFalselyClassify checks
// that merely starting with "recovery: " is not enough to match one of
// the specific known shapes: a crafted line that only shares the
// generic prefix, not a full known static prefix, still falls through
// to the generic byte-count diagnostic rather than being classified (and
// so it is never echoed either way).
func TestClassifyChildStderr_PrefixLookalike_DoesNotFalselyClassify(t *testing.T) {
	line := "recovery: \x1b[31minjected-control-chars\x1b[0m\n"
	got := classifyChildStderr(line)
	if strings.ContainsAny(got, "\x1b") {
		t.Errorf("classifyChildStderr(%q) = %q, want control characters never passed through", line, got)
	}
	if !strings.Contains(got, "unrecognized diagnostic") {
		t.Errorf("classifyChildStderr(%q) = %q, want the generic fallback for a line that is not one of the known static shapes", line, got)
	}
}

// TestClassifyChildStderr_CleanupEPermFailure_PreservesStructuredFields
// covers the second review blocker: collapsing every "action ... failed"
// diagnostic to the same undifferentiated label discards the one
// structured, already-safe information a cleanupLeftoverProcesses EPERM
// failure carries -- which action (and, for cancel, which kill point,
// K7), which engine, that the role was "agent", and the numeric
// process-group id the kernel refused to signal. classifyChildStderr
// must now surface exactly those fields instead of the generic label,
// for both the "recovery:" and "engine-harness:" prefixes. "approve" is
// deliberately not exercised here: see
// TestClassifyChildStderr_ApproveNeverClassifiesAsCleanupEPerm, the
// cross-review regression for why no case in this table may ever use
// it.
func TestClassifyChildStderr_CleanupEPermFailure_PreservesStructuredFields(t *testing.T) {
	cases := []struct {
		name string
		line string
		want string
	}{
		{
			name: "recovery cancel K7",
			line: `recovery: action "cancel" on engine "stub" failed: cleanupLeftoverProcesses: role=agent: signaling process group 4242: operation not permitted` + "\n",
			want: `recovery: action failed (op=cancel/K7 engine=stub role=agent pgid=4242 errno=EPERM)`,
		},
		{
			name: "engine-harness cancel K7, double-approval engine",
			line: `engine-harness: action "cancel" on engine "stub-double-approval" failed: cleanupLeftoverProcesses: role=agent: signaling process group 99: operation not permitted` + "\n",
			want: `engine-harness: action failed (op=cancel/K7 engine=stub-double-approval role=agent pgid=99 errno=EPERM)`,
		},
		{
			name: "resume has no kill-point category",
			line: `recovery: action "resume" on engine "stub" failed: cleanupLeftoverProcesses: role=agent: signaling process group 7: operation not permitted` + "\n",
			want: `recovery: action failed (op=resume engine=stub role=agent pgid=7 errno=EPERM)`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := classifyChildStderr(c.line)
			if got != c.want {
				t.Errorf("classifyChildStderr(%q) = %q, want %q", c.line, got, c.want)
			}
		})
	}
}

// TestClassifyChildStderr_CleanupFailure_UnsafeFieldsFallBackToGeneric
// is the negative companion: classifyActionFailure must never guess at a
// partial decomposition. A role outside classifyRole's fixed enum, or an
// error that is not exactly the kernel's own EPERM text, falls back to
// classifyChildStderr's existing generic "action failed" label -- the
// same one TestClassifyChildStderr_KnownPrefix_NeverEchoesDynamicSuffix
// already pins for arbitrary dynamic suffixes -- rather than embedding
// any of this diagnostic's unvalidated text.
func TestClassifyChildStderr_CleanupFailure_UnsafeFieldsFallBackToGeneric(t *testing.T) {
	cases := []struct {
		name string
		line string
	}{
		{
			name: "role not in classifyRole's enum",
			line: `recovery: action "cancel" on engine "stub" failed: cleanupLeftoverProcesses: role=github: signaling process group 4242: operation not permitted` + "\n",
		},
		{
			name: "not an EPERM errno",
			line: `recovery: action "cancel" on engine "stub" failed: cleanupLeftoverProcesses: role=agent: signaling process group 4242: no such file or directory` + "\n",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := classifyChildStderr(c.line)
			if got != "recovery: action failed" {
				t.Errorf("classifyChildStderr(%q) = %q, want the generic fallback \"recovery: action failed\", never a partial decomposition", c.line, got)
			}
		})
	}
}

// TestClassifyChildStderr_MaliciousOrUnknownOpAndEngine_FallBackToGeneric
// is the cross-review regression for actionFailureCleanupEPermPattern's
// op and engine fields once used to be open character classes
// ([a-z]+ and [A-Za-z0-9_.-]{1,64}): a crafted or corrupted line whose
// op or engine was never one this codebase's own child-mode dispatch
// (spike/cmd/recovery/main.go's validActions/harness.Lookup,
// internal/engine's runHarnessChild) can actually produce -- an
// unregistered engine, an overlong one, or an action no registered
// engine ever reaches a cleanup call site from -- must never be
// decomposed as though it were a genuine producer, even when every
// other part of the line matches one of the two real cleanup shapes
// exactly. Each must fall through to the safe, fixed, generic label.
func TestClassifyChildStderr_MaliciousOrUnknownOpAndEngine_FallBackToGeneric(t *testing.T) {
	overlongEngine := strings.Repeat("a", 500)
	cases := []struct {
		name string
		line string
	}{
		{
			name: "unregistered engine, otherwise well-formed",
			line: `recovery: action "cancel" on engine "not-a-real-engine" failed: cleanupLeftoverProcesses: role=agent: signaling process group 4242: operation not permitted` + "\n",
		},
		{
			name: "overlong engine name",
			line: fmt.Sprintf(`recovery: action "cancel" on engine %q failed: cleanupLeftoverProcesses: role=agent: signaling process group 4242: operation not permitted`+"\n", overlongEngine),
		},
		{
			name: "injected engine field with quotes and control characters",
			line: "recovery: action \"cancel\" on engine \"stub\\\"\x1b[31m\" failed: cleanupLeftoverProcesses: role=agent: signaling process group 4242: operation not permitted\n",
		},
		{
			name: "op start never reaches a cleanup call site in any registered engine",
			line: `recovery: action "start" on engine "stub" failed: cleanupLeftoverProcesses: role=agent: signaling process group 4242: operation not permitted` + "\n",
		},
		{
			name: "op approve never reaches a cleanup call site in any registered engine (the fixed invented fixture)",
			line: `recovery: action "approve" on engine "stub-double-approval" failed: cleanupLeftoverProcesses: role=agent: signaling process group 99: operation not permitted` + "\n",
		},
		{
			name: "unknown op entirely",
			line: `recovery: action "launch" on engine "stub" failed: cleanupLeftoverProcesses: role=agent: signaling process group 4242: operation not permitted` + "\n",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := classifyChildStderr(c.line)
			if got != "recovery: action failed" {
				t.Errorf("classifyChildStderr(%q) = %q, want the generic fallback \"recovery: action failed\", never a partial decomposition", c.line, got)
			}
			if strings.Contains(got, "errno=EPERM") {
				t.Errorf("classifyChildStderr(%q) = %q, a malicious/unknown op or engine must never be reported as a verified cleanup-EPERM failure", c.line, got)
			}
		})
	}
}

// TestClassifyChildStderr_ApproveNeverClassifiesAsCleanupEPerm is the
// cross-review regression for run_test.go's own former K6 fixture: that
// fixture hand-invented a line claiming an "approve" action failed with
// spike/harness/stub's cleanupLeftoverProcesses EPERM text, a scenario
// that cannot actually happen. Neither (*stub.engine).Approve (which
// only ever calls persistDecision, then applyApproval, then announces
// K6 -- see spike/harness/stub/engine.go) nor internal/engine's real
// shim's Approve (which only ever calls eng.Send, then re-reads the
// decided decision, then records it counted -- see
// internal/engine/harness_engine_shim_test.go) ever calls a cleanup
// routine at all; only Resume and Cancel do. So this exact invented
// shape, and any other combination of action="approve" with a
// cleanup-EPERM-shaped message, must always fall back to the generic
// label, never the structured one -- proven by the two negative cases
// here and by TestClassifyChildStderr_MaliciousOrUnknownOpAndEngine_FallBackToGeneric's
// "op approve" case above.
func TestClassifyChildStderr_ApproveNeverClassifiesAsCleanupEPerm(t *testing.T) {
	for _, prefix := range []string{"recovery", "engine-harness"} {
		line := fmt.Sprintf(`%s: action "approve" on engine "stub" failed: cleanupLeftoverProcesses: role=agent: signaling process group 4242: operation not permitted`+"\n", prefix)
		got := classifyChildStderr(line)
		want := prefix + ": action failed"
		if got != want {
			t.Errorf("classifyChildStderr(%q) = %q, want the generic fallback %q: approve can never genuinely produce a cleanup-EPERM diagnostic", line, got, want)
		}
	}
}

// TestClassifyChildStderr_ApproveFailure_RealStubProducer_ClassifiesAsInvalidHome
// is the real-producer regression this package's review asked for: the
// actual stub engine's Approve (see spike/harness/stub/engine.go) calls
// persistDecision first, which calls validEnvHome before writing
// anything -- so an empty -home, exactly as a real misconfigured child
// invocation would pass, makes the real recovery binary fail inside
// that real producer, not a hand-typed string. runChild's own
// childFailureCause (spike/cmd/recovery/main.go) recognizes
// validEnvHome's ErrInvalidHome sentinel via errors.Is and writes the
// fixed literal "invalid-home" cause, never persistDecision's raw
// "stub: invalid env.Home: ..." text, and classifyChildStderr must
// decompose that fixed shape into a distinct, useful label -- never the
// structured cleanup-EPERM fields (persistDecision never reaches a
// cleanup call site), and never the undifferentiated generic fallback
// either, now that this cause has a producer-level category of its own.
func TestClassifyChildStderr_ApproveFailure_RealStubProducer_ClassifiesAsInvalidHome(t *testing.T) {
	f := childFlags{
		engine:    "stub",
		home:      "", // triggers persistDecision's real validEnvHome failure
		action:    "approve",
		runID:     "r1",
		step:      "K6",
		attemptID: "a1",
		gate:      "g1",
		approver:  "alice",
		approved:  true,
	}
	err := runChildToCompletion(context.Background(), testRecoveryBinary, f)
	if err == nil {
		t.Fatal("runChildToCompletion with an empty -home on approve = nil error, want a failure")
	}
	want := "(child stderr: recovery: action failed (op=approve engine=stub cause=invalid-home))"
	if !strings.Contains(err.Error(), want) {
		t.Errorf("runChildToCompletion error = %q, want it to carry the distinct fixed label %q", err.Error(), want)
	}
	if strings.Contains(err.Error(), "env.Home") || strings.Contains(err.Error(), "errno=EPERM") {
		t.Errorf("runChildToCompletion error = %q, must never leak persistDecision's raw message or misclassify it as a cleanup-EPERM failure", err.Error())
	}
}

// TestClassifyChildStderr_ApproveFailure_RealEngineAdapterSend_ClassifiesAsNoMatchingWait
// is the other real-producer regression this package's review asked
// for: internal/engine's real shim's Approve (harness_engine_shim_test.go)
// delivers the decision via eng.Send, this module's actual
// internal/engine.Engine.Send -- and Send's own documented, exported
// sentinel (ErrNoMatchingWait, returned whenever runID is not currently
// waiting for approval at this gate/attempt, including after an
// interrupted Start that never reached RunWaitingApproval) is exactly
// the shape a genuine "approve" failure from that boundary carries.
// runHarnessChild's own harnessChildFailureCause
// (harness_shim_test.go) recognizes that sentinel via errors.Is and
// writes the fixed literal "no-matching-wait" cause -- exercised
// directly in internal/engine's own TestHarnessChildFailureCause_RealSend_ClassifiesAsNoMatchingWait,
// which calls the real Engine.Send to obtain this exact error value --
// so the line built here is exactly what that real producer path emits,
// not a hand-typed string, and classifyChildStderr must decompose it
// into a distinct, useful label rather than the undifferentiated
// generic fallback.
func TestClassifyChildStderr_ApproveFailure_RealEngineAdapterSend_ClassifiesAsNoMatchingWait(t *testing.T) {
	line := fmt.Sprintf("engine-harness: action %q on engine %q failed: no-matching-wait\n", "approve", "engine-adapter")
	got := classifyChildStderr(line)
	want := `engine-harness: action failed (op=approve engine=engine-adapter cause=no-matching-wait)`
	if got != want {
		t.Errorf("classifyChildStderr(%q) = %q, want %q", line, got, want)
	}
	// coreengine.ErrNoMatchingWait is this fixture's real producer-side
	// anchor: the fixed "no-matching-wait" cause above must never be
	// accompanied by the sentinel's own dynamic Error() text, which
	// would mean some caller fell back to %v formatting it after all.
	if strings.Contains(got, coreengine.ErrNoMatchingWait.Error()) {
		t.Errorf("classifyChildStderr(%q) = %q, must never embed ErrNoMatchingWait's own text", line, got)
	}
}

// TestClassifyChildStderr_RealEngineAdapterCleanupEPerm_PreservesStructuredFields
// is the regression for a real cross-review blocker: every table above
// only ever classified spike/harness/stub's own
// cleanupLeftoverProcesses-wrapped EPERM text, a shape a genuine engine
// adapter under test never actually produces. internal/engine's own
// shim (harness_engine_shim_test.go's Resume) calls this package's own
// KillLeftoverProcesses directly, never stub's cleanupLeftoverProcesses,
// so a real K2/K6/K7-resume EPERM from a production-shaped engine
// adapter is wrapped by this package's own wrapKillErr (invariant.go),
// not stub's. The fixture here is built by calling that real function,
// not by hand-inventing a string, so this proves the pattern actually
// matches what the real producer emits, not merely what a test author
// assumed it would look like.
func TestClassifyChildStderr_RealEngineAdapterCleanupEPerm_PreservesStructuredFields(t *testing.T) {
	cases := []struct {
		name   string
		prefix string
		op     string
		engine string
		pid    int
		want   string
	}{
		{
			name:   "engine-harness resume after K2 (the real shim's own path)",
			prefix: "engine-harness", op: "resume", engine: "engine-adapter", pid: 4242,
			want: `engine-harness: action failed (op=resume engine=engine-adapter role=agent pgid=4242 errno=EPERM)`,
		},
		{
			name: "recovery cancel after K7", prefix: "recovery", op: "cancel", engine: "engine-adapter", pid: 99,
			want: `recovery: action failed (op=cancel/K7 engine=engine-adapter role=agent pgid=99 errno=EPERM)`,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			realErr := wrapKillErr(syscall.EPERM, c.pid, "agent")
			line := fmt.Sprintf("%s: action %q on engine %q failed: %v\n", c.prefix, c.op, c.engine, realErr)
			got := classifyChildStderr(line)
			if got != c.want {
				t.Errorf("classifyChildStderr(%q) = %q, want %q", line, got, c.want)
			}
		})
	}
}

// TestClassifyChildStderr_RealEngineAdapterCleanupFailure_UnsafeRoleFallsBackToGeneric
// is the real-shape negative companion to
// TestClassifyChildStderr_CleanupFailure_UnsafeFieldsFallBackToGeneric:
// invariant.go's own wrapKillErr takes whatever role string its caller
// passes, so a future caller (or a corrupted procs.json entry) outside
// classifyRole's "agent" enum must still fall back to the generic label,
// never a partial decomposition, in this real shape exactly as it
// already does in stub's.
func TestClassifyChildStderr_RealEngineAdapterCleanupFailure_UnsafeRoleFallsBackToGeneric(t *testing.T) {
	realErr := wrapKillErr(syscall.EPERM, 4242, "github")
	line := fmt.Sprintf("engine-harness: action %q on engine %q failed: %v\n", "cancel", "engine-adapter", realErr)
	got := classifyChildStderr(line)
	if got != "engine-harness: action failed" {
		t.Errorf("classifyChildStderr(%q) = %q, want the generic fallback, never a partial decomposition", line, got)
	}
}

// TestClassifyChildStderr_ResumeCleanupViaTagCleanupFailure_AgentEPermStillDecomposed
// is the pass 2 review's positive regression: tightening
// TagCleanupFailure's exemption to require sig.err == syscall.EPERM
// exactly must not disturb the one case it is still meant to leave
// untouched. This drives the real production pipeline -- wrapKillErr
// (the real producer, as shimEngine.Resume's own leading cleanup sweep
// would hit it) through TagCleanupFailure (as Resume's own call site
// applies it) into the exact line format runHarnessChild writes to
// stderr -- and confirms classifyChildStderr still decomposes it via
// classifyCleanupEPerm's structured fields, never the coarser
// cleanup-stage label. No signal is actually sent: wrapKillErr is called
// directly with the sentinel, exactly as a genuine signaling failure
// would already have been resolved into it by the time this runs.
func TestClassifyChildStderr_ResumeCleanupViaTagCleanupFailure_AgentEPermStillDecomposed(t *testing.T) {
	tagged := TagCleanupFailure(wrapKillErr(syscall.EPERM, 4242, "agent"))
	line := fmt.Sprintf("engine-harness: action %q on engine %q failed: %v\n", "resume", "engine-adapter", tagged)
	got := classifyChildStderr(line)
	want := `engine-harness: action failed (op=resume engine=engine-adapter role=agent pgid=4242 errno=EPERM)`
	if got != want {
		t.Errorf("classifyChildStderr(%q) = %q, want %q", line, got, want)
	}
}

// TestClassifyChildStderr_ResumeCleanupViaTagCleanupFailure_AgentNonEpermGetsBoundedLabel
// is the pass 2 review's negative regression: wrapKillErr never
// restricts what error it wraps, so a role-"agent" signal failure is not
// by itself proof of the one shape classifyCleanupEPerm can decompose.
// Before this fix, TagCleanupFailure's role-only check would have
// exempted this from tagging entirely, and classifyChildStderr -- whose
// classifyCleanupEPerm only matches a line ending in exactly "operation
// not permitted" -- would then have collapsed it to the same
// undifferentiated generic fallback the whole K2 cleanup classification
// gap was about. Both cases (an unrelated errno, and EPERM reached only
// through a wrapping layer, so the formatted line no longer ends
// immediately in "operation not permitted") must now still produce
// CleanupFailureClass's bounded "other" label via the real production
// pipeline -- wrapKillErr, TagCleanupFailure, the real stderr line
// format, classifyChildStderr -- never a raw errno or the wrapper's own
// text. No signal is actually sent.
func TestClassifyChildStderr_ResumeCleanupViaTagCleanupFailure_AgentNonEpermGetsBoundedLabel(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"unrelated errno", syscall.EINVAL},
		{"EPERM reached only through a wrapper", fmt.Errorf("retrying: %w", syscall.EPERM)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tagged := TagCleanupFailure(wrapKillErr(tc.err, 4242, "agent"))
			line := fmt.Sprintf("engine-harness: action %q on engine %q failed: %v\n", "resume", "engine-adapter", tagged)
			got := classifyChildStderr(line)
			want := `engine-harness: action failed (op=resume engine=engine-adapter cleanup=other)`
			if got != want {
				t.Errorf("classifyChildStderr(%q) = %q, want %q (bounded, not exempted)", line, got, want)
			}
			if strings.Contains(got, "4242") || strings.Contains(got, "EPERM") || strings.Contains(got, "EINVAL") || strings.Contains(got, "retrying") {
				t.Errorf("classifyChildStderr(%q) = %q leaked raw detail instead of the bounded label", line, got)
			}
		})
	}
}

// TestNewAnnouncingChild_DescendantInheritsStderr_WaitDoesNotHang is the
// regression for a real hang: when cmd.Stderr is a plain io.Writer (not
// an *os.File), the exec package pipes it through its own internal
// goroutine and Wait() blocks until that pipe reaches EOF -- which never
// happens if a descendant the child forked (and did not itself close on
// exec) still holds the write end open, even after the directly-exec'd
// child has already exited. A capture mechanism built on an *os.File
// pipe, read independently of Wait(), must let Wait() return the moment
// the direct child exits, regardless of what any inherited descendant
// still has open.
// stopOwnedDescendant uses the PID written by this test's shell and verifies
// its start time and group before signaling it. The shell leader has exited,
// so its numeric group ID alone cannot authorize cleanup.
func stopOwnedDescendant(t *testing.T, pgid int, pidFile string) {
	t.Helper()
	data, err := os.ReadFile(pidFile) //nolint:gosec // path belongs to this test's private temp dir
	if err != nil {
		t.Errorf("read descendant pid: %v", err)
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Errorf("parse descendant pid: %v", err)
		return
	}
	id, err := procs.DefaultLookup(pid)
	if errors.Is(err, procs.ErrProcessNotFound) {
		if ProcessGroupAlive(pgid) {
			t.Errorf("descendant %d is absent while group %d remains live", pid, pgid)
		}
		return
	}
	if err != nil || id.GroupID != pgid || id.StartTime <= 0 {
		t.Errorf("descendant %d has invalid identity %+v: %v", pid, id, err)
		return
	}
	alive, err := VerifySingleLeftover(pid, id.StartTime)
	if err != nil {
		t.Errorf("verify descendant %d: %v", pid, err)
		return
	}
	if alive {
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			t.Errorf("stop descendant %d: %v", pid, err)
		}
	}
	deadline := time.Now().Add(time.Second)
	for ProcessGroupAlive(pgid) {
		if !time.Now().Before(deadline) {
			t.Errorf("group %d remained live after stopping owned descendant %d", pgid, pid)
			return
		}
		time.Sleep(time.Millisecond)
	}
}

func TestNewAnnouncingChild_DescendantInheritsStderr_WaitDoesNotHang(t *testing.T) {
	childPIDFile := filepath.Join(t.TempDir(), "descendant.pid")
	script := fmt.Sprintf(`
exec 3>&- 4>&-
sleep 30 </dev/null >/dev/null & echo $! > %q
exit 0
`, childPIDFile)
	ap, _, err := newAnnouncingChild(context.Background(), "/bin/sh", []string{"-c", script})
	if err != nil {
		t.Fatalf("newAnnouncingChild: %v", err)
	}
	pid := ap.Cmd.Process.Pid
	t.Cleanup(func() { stopOwnedDescendant(t, pid, childPIDFile) })

	for {
		_, ok, err := ap.Events.Next()
		if err != nil {
			t.Fatalf("reading announcements: %v", err)
		}
		if !ok {
			break
		}
	}

	done := make(chan error, 1)
	go func() { done <- ap.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("ap.Wait() = %v, want nil (the direct child itself exits 0)", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ap.Wait() did not return within 2s -- a descendant inheriting the stderr pipe must never block Cmd.Wait()")
	}

	stopOwnedDescendant(t, pid, childPIDFile)
	if ProcessGroupAlive(pid) {
		t.Errorf("process group %d (the background sleep) is still alive after cleanup -- leaked", pid)
	}
}

// TestCapturedStderr_DrainGoroutine_BoundedWhenDescendantHoldsPipeOpen is
// the regression for the second half of the review blocker: draining
// stderr through our own goroutine stops Cmd.Wait() from hanging, but
// without a bound of its own that goroutine (and its open read end of
// the pipe) would leak indefinitely whenever a descendant inherits the
// write end -- one leaked goroutine and fd per such invocation, forever,
// across a long-running harness loop. drain must close its pipe and
// signal done within childStderrDrainTimeout regardless, and whatever
// it did capture before giving up must still be exactly what the direct
// child itself wrote.
func TestCapturedStderr_DrainGoroutine_BoundedWhenDescendantHoldsPipeOpen(t *testing.T) {
	childPIDFile := filepath.Join(t.TempDir(), "descendant.pid")
	script := fmt.Sprintf(`
exec 3>&- 4>&-
sleep 30 </dev/null >/dev/null & echo $! > %q
echo partial-output 1>&2
exit 0
`, childPIDFile)
	ap, stderr, err := newAnnouncingChild(context.Background(), "/bin/sh", []string{"-c", script})
	if err != nil {
		t.Fatalf("newAnnouncingChild: %v", err)
	}
	pid := ap.Cmd.Process.Pid
	t.Cleanup(func() { stopOwnedDescendant(t, pid, childPIDFile) })

	for {
		_, ok, err := ap.Events.Next()
		if err != nil {
			t.Fatalf("reading announcements: %v", err)
		}
		if !ok {
			break
		}
	}
	if err := ap.Wait(); err != nil {
		t.Errorf("ap.Wait() = %v, want nil", err)
	}
	stderr.signalExited()

	select {
	case <-stderr.done:
	case <-time.After(childStderrDrainTimeout + 2*time.Second):
		t.Fatal("capturedStderr.drain did not stop within childStderrDrainTimeout even though a descendant still holds the pipe open -- goroutine/fd leak")
	}
	if got := stderr.buf.String(); got != "partial-output" {
		t.Errorf("stderr.buf.String() = %q, want %q (exactly what the direct child itself wrote before the descendant kept the fd open)", got, "partial-output")
	}

	stopOwnedDescendant(t, pid, childPIDFile)
	if ProcessGroupAlive(pid) {
		t.Errorf("process group %d (the background sleep) is still alive after cleanup -- leaked", pid)
	}
}

// TestCapturedStderr_LiveChildWritingPastDrainTimeout_NotLost is the
// regression for the first review blocker: the old drain set a read
// deadline of childStderrDrainTimeout (2s) from when its goroutine
// started, not from when the direct child actually exited. A child that
// is still alive and legitimately writing to its own stderr past that
// mark would have its pipe's read end closed out from under it,
// SIGPIPE/EPIPE-ing its next write and losing the delayed diagnostic,
// even though the child's own exit (and exit code) is otherwise
// perfectly normal. Bounding from signalExited instead of goroutine
// start means a still-live child is never bounded at all.
func TestCapturedStderr_LiveChildWritingPastDrainTimeout_NotLost(t *testing.T) {
	script := `
sleep 2.2
echo delayed-diagnostic 1>&2
exit 3
`
	ap, stderr, err := newAnnouncingChild(context.Background(), "/bin/sh", []string{"-c", script})
	if err != nil {
		t.Fatalf("newAnnouncingChild: %v", err)
	}
	pid := ap.Cmd.Process.Pid
	t.Cleanup(func() { _ = KillProcessGroupUntilDead(pid, 5*time.Second) })

	for {
		_, ok, err := ap.Events.Next()
		if err != nil {
			t.Fatalf("reading announcements: %v", err)
		}
		if !ok {
			break
		}
	}
	waitErr := ap.Wait()
	stderr.signalExited()
	if waitErr == nil {
		t.Fatal("ap.Wait() = nil, want the script's exit status 3")
	}
	if got := stderr.awaited(); got != "delayed-diagnostic" {
		t.Errorf("stderr.awaited() = %q, want %q -- a diagnostic written by a still-live child past the old 2s-from-start deadline must not be lost, and the child's own exit must stay unaffected (SIGPIPE/EPIPE must never reach it)", got, "delayed-diagnostic")
	}
}

// TestCapturedStderr_Awaited_NeverRacesEarlyReadAcrossManyRuns is the
// regression for the other half of the review blocker: with no
// synchronization beyond boundedBuffer's own mutex, a read of the
// captured text right after Wait() returns can run ahead of drain's
// last Write -- not a data race (the mutex rules that out), but a real
// logical race that can under-report a diagnostic that was genuinely
// available moments later. awaited() now waits for drain itself to
// finish instead of racing a fixed wall-clock grace against it, so this
// can never under-report; run many iterations, intended to also be run
// under -race and -count>1, to make that reliable rather than
// incidental.
func TestCapturedStderr_Awaited_NeverRacesEarlyReadAcrossManyRuns(t *testing.T) {
	for i := 0; i < 20; i++ {
		ap, stderr, err := newAnnouncingChild(context.Background(), "/bin/sh", []string{"-c", "echo boom-diagnostic 1>&2; exit 7"})
		if err != nil {
			t.Fatalf("iteration %d: newAnnouncingChild: %v", i, err)
		}
		for {
			_, ok, err := ap.Events.Next()
			if err != nil {
				t.Fatalf("iteration %d: reading announcements: %v", i, err)
			}
			if !ok {
				break
			}
		}
		if err := ap.Wait(); err == nil {
			t.Fatalf("iteration %d: ap.Wait() = nil, want the script's exit status 7", i)
		}
		stderr.signalExited()
		if got := stderr.awaited(); got != "boom-diagnostic" {
			t.Fatalf("iteration %d: awaited() = %q, want %q -- an early, unsynchronized read must never race drain's last write", i, got, "boom-diagnostic")
		}
	}
}

// TestCapturedStderr_DrainTimeout_JoinsCopyGoroutineBeforeClosingDone is
// the regression for the third cross-review blocker: on the
// childStderrDrainTimeout branch, drain used to close r and c.done
// (via its own deferred calls) without ever waiting for the io.Copy
// goroutine it spawned to actually finish -- closing r only unblocks
// that goroutine's pending Read, it does not prove the goroutine has
// finished writing what it already read into c.buf before c.done
// closes. This drives the real codepath directly (this package's own
// drain, not a derived behavior through a subprocess) with a real
// os.Pipe and a descendant that both holds the write end open past the
// timeout and keeps writing into it right up to that boundary, exactly
// the still-live-write window the join must cover: with the fix, every
// byte drain's own goroutine had already read off the pipe by the time
// it stops is guaranteed captured before done closes; repeated across
// many iterations (the same logical-race technique
// TestCapturedStderr_Awaited_NeverRacesEarlyReadAcrossManyRuns already
// uses here, since boundedBuffer's mutex rules out a true data race,
// leaving only this ordering guarantee to prove) makes a regression
// reliable instead of incidental.
func TestCapturedStderr_DrainTimeout_JoinsCopyGoroutineBeforeClosingDone(t *testing.T) {
	for i := 0; i < 5; i++ {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatalf("iteration %d: os.Pipe: %v", i, err)
		}

		c := newCapturedStderr(64)
		drainDone := make(chan struct{})
		go func() {
			c.drain(r)
			close(drainDone)
		}()

		writeErrAt := make(chan time.Time, 1)
		writerDone := make(chan struct{})
		started := time.Now()
		go func() {
			defer close(writerDone)
			defer func() { _ = w.Close() }()
			// Keeps writing right up to, and past, childStderrDrainTimeout
			// -- the still-live-write window the join must cover -- until
			// closing r (which the fix does before joining, same as
			// before) makes the next Write fail.
			deadline := started.Add(childStderrDrainTimeout + 2*time.Second)
			for time.Now().Before(deadline) {
				if _, err := w.Write([]byte("x")); err != nil {
					writeErrAt <- time.Now()
					return
				}
				time.Sleep(time.Millisecond)
			}
			writeErrAt <- time.Time{}
		}()

		// The direct child is already gone; only this still-writing
		// descendant holds w open, forcing drain down the timeout branch.
		c.signalExited()

		select {
		case <-drainDone:
		case <-time.After(childStderrDrainTimeout + 2*time.Second):
			t.Fatalf("iteration %d: drain did not finish within childStderrDrainTimeout -- timeout branch must still close r and join, never hang", i)
		}

		got := c.awaited()
		if len(got) > 64 || strings.Trim(got, "x") != "" {
			t.Fatalf("iteration %d: awaited() = %q, want only up-to-64 'x' bytes (whatever drain's goroutine had actually read and written before the join), never corrupted or truncated mid-write", i, got)
		}

		<-writerDone
		if errAt := <-writeErrAt; errAt.IsZero() || errAt.Sub(started) > childStderrDrainTimeout+time.Second {
			t.Fatalf("iteration %d: writer never saw a write error shortly after childStderrDrainTimeout -- r must be closed once the timeout fires, same as before this fix", i)
		}
		_ = w.Close()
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
	stderr.signalExited()
	if got := stderr.awaited(); got != "boom-diagnostic" {
		t.Errorf("stderr.awaited() = %q, want %q: newAnnouncingChild must capture the child's stderr for diagnosis", got, "boom-diagnostic")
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
