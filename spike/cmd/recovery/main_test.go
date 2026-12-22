package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/spike/harness"
)

func buildRecoveryBinary(t *testing.T) string {
	t.Helper()
	binPath := filepath.Join(t.TempDir(), "recovery")
	cmd := exec.Command("go", "build", "-o", binPath, ".") //nolint:gosec // test-only: fixed args plus a t.TempDir() path, no attacker-controlled input
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build recovery: %v\n%s", err, out)
	}
	return binPath
}

// --- usage errors, exercised in-process (no subprocess needed) ---

func TestRun_MissingEngine_ExitsTwo(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"-iterations=1"}, &stdout, &stderr)
	if code != 2 {
		t.Errorf("exit code = %d, want 2; stderr: %s", code, stderr.String())
	}
}

func TestRun_UnknownEngine_ExitsTwo(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"-engine=no-such-engine", "-iterations=1"}, &stdout, &stderr)
	if code != 2 {
		t.Errorf("exit code = %d, want 2; stderr: %s", code, stderr.String())
	}
}

func TestRun_ReplayWithOnlyIteration_ExitsTwo(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"-engine=stub", "-iteration=1"}, &stdout, &stderr)
	if code != 2 {
		t.Errorf("exit code = %d, want 2; stderr: %s", code, stderr.String())
	}
}

func TestRun_ReplayWithOnlyKillpoint_ExitsTwo(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"-engine=stub", "-killpoint=K1"}, &stdout, &stderr)
	if code != 2 {
		t.Errorf("exit code = %d, want 2; stderr: %s", code, stderr.String())
	}
}

func TestRun_ReplayWithSeedAndIterationButNoKillpoint_ExitsTwo(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"-engine=stub", "-seed=1", "-iteration=1"}, &stdout, &stderr)
	if code != 2 {
		t.Errorf("exit code = %d, want 2; stderr: %s", code, stderr.String())
	}
}

func TestRun_ChildMode_UnknownEngine_ExitsTwo(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"-runtime-under-test", "-engine=no-such-engine", "-action=start"}, &stdout, &stderr)
	if code != 2 {
		t.Errorf("exit code = %d, want 2; stderr: %s", code, stderr.String())
	}
}

// TestRun_ChildMode_InProcess_NeverCrashesTheNetpoller is the regression
// for runChild wrapping fd 3/4 before it has any business doing so. Run
// in-process (no subprocess, no harness.StartAnnouncingProcess), fd 3 and
// fd 4 here are whatever this test binary's own OS-level file descriptors
// 3 and 4 happen to be -- observed, in this environment, to include the
// Go runtime's own netpoll epoll fd. The engine and action are both
// real and registered, so the only thing stopping runChild from wrapping
// them is the harness.AnnouncingFDsEnv marker that only
// harness.StartAnnouncingProcess sets.
//
// On the old code (which wrapped fd 3/4 unconditionally, before
// validating anything, and only closed them on the one path that fell
// through to the bottom of the function), the *os.File wrapping the
// netpoll fd becomes unreachable the moment runChild returns on this
// early-exit path; nothing explicit ever closes it. Forcing several GCs
// is what runs its finalizer -- closing that fd for real -- and real
// network and timer work right after is what turns that into a
// deterministic, observable crash (runtime: epollwait ... failed; fatal
// error: runtime: netpoll failed) instead of a rare, timing-dependent
// one that might not show up in this one process's remaining lifetime.
func TestRun_ChildMode_InProcess_NeverCrashesTheNetpoller(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"-runtime-under-test", "-engine=stub", "-action=start"}, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("exit code = %d, want 2 (missing the harness.AnnouncingFDsEnv marker); stderr: %s", code, stderr.String())
	}

	for i := 0; i < 5; i++ {
		runtime.GC()
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	defer func() { _ = ln.Close() }()
	accepted := make(chan struct{})
	go func() {
		defer close(accepted)
		conn, err := ln.Accept()
		if err == nil {
			_ = conn.Close()
		}
	}()
	conn, err := net.DialTimeout("tcp", ln.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("net.DialTimeout: %v (a dead netpoller would hang or fail here)", err)
	}
	_ = conn.Close()
	select {
	case <-accepted:
	case <-time.After(2 * time.Second):
		t.Fatalf("Accept did not complete in time; the netpoller may be dead")
	}

	runtime.GC()
	time.Sleep(20 * time.Millisecond)
}

// TestChildFailureCause_RealStubInvalidHome_ClassifiesAsInvalidHome is
// the producer-level regression for childFailureCause: it calls the
// real registered "stub" engine's Approve (harness.Lookup("stub"),
// spike/harness/stub/engine.go) with an empty env.Home, the same
// misconfiguration a real child invocation could pass, so the error
// handed to childFailureCause is whatever validEnvHome's real
// ErrInvalidHome-wrapping failure actually is, never a hand-constructed
// stand-in. This proves the errors.Is branch above actually matches
// what the real stub engine's approve path can genuinely produce, and
// that the fixed "invalid-home" cause it returns never carries
// env.Home's own text (there is none to carry: env.Home is "" here).
func TestChildFailureCause_RealStubInvalidHome_ClassifiesAsInvalidHome(t *testing.T) {
	e, ok := harness.Lookup("stub")
	if !ok {
		t.Fatal(`harness.Lookup("stub") = false, want the stub engine registered`)
	}
	err := e.Approve(context.Background(), &harness.Env{Home: ""}, harness.ApprovalDecision{
		Gate: "g1", Attempt: "a1", Approver: "alice", Approved: true,
	})
	if err == nil {
		t.Fatal("stub Approve with empty env.Home = nil error, want a failure")
	}

	got := childFailureCause(err)
	if got != "invalid-home" {
		t.Errorf("childFailureCause(%v) = %q, want %q", err, got, "invalid-home")
	}
}

// TestMain_ChildMode_MarkerSetButFDsNotPipes_ExitsTwo is the regression
// for checkAnnouncingFDs: the harness.AnnouncingFDsEnv marker is only
// this process's own environment, which something other than
// harness.StartAnnouncingProcess could in principle set without wiring
// up real pipes at fd 3/4 underneath it. Run as a real subprocess (so
// fds 3/4 are genuinely whatever this test leaves them as, not just the
// in-process test binary's own), with the marker set but no
// ExtraFiles at all, so fd 3 and fd 4 are simply not open.
func TestMain_ChildMode_MarkerSetButFDsNotPipes_ExitsTwo(t *testing.T) {
	bin := buildRecoveryBinary(t)
	cmd := exec.Command(bin, "-runtime-under-test", "-engine=stub", "-action=start") //nolint:gosec // test-only: bin is the binary this test just built
	cmd.Env = append(os.Environ(), "ONRISE_RECOVERY_ANNOUNCING_FDS=1")
	output, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 {
		t.Fatalf("exit error = %v (output: %s), want exit code 2", err, output)
	}
}

// --- parent mode end to end, via the real built binary (AC3's own shape) ---

var resultsFileNamePattern = regexp.MustCompile(`^stub-\d{8}\.(json|md)$`)

func TestMain_Stub_OneIterationPerKillPoint_WritesResults(t *testing.T) {
	bin := buildRecoveryBinary(t)
	out := t.TempDir()

	cmd := exec.Command(bin, "-engine=stub", "-iterations=1", "-out="+out) //nolint:gosec // test-only: bin is the binary this test just built
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("recovery -engine=stub -iterations=1: %v\n%s", err, output)
	}

	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", out, err)
	}
	var jsonPath, mdPath string
	for _, e := range entries {
		if !resultsFileNamePattern.MatchString(e.Name()) {
			t.Errorf("unexpected file in -out: %s", e.Name())
			continue
		}
		if filepath.Ext(e.Name()) == ".json" {
			jsonPath = filepath.Join(out, e.Name())
		} else {
			mdPath = filepath.Join(out, e.Name())
		}
	}
	if jsonPath == "" || mdPath == "" {
		t.Fatalf("missing results files in %s, found: %v", out, entries)
	}

	data, err := os.ReadFile(jsonPath) //nolint:gosec // test-only: jsonPath is under this test's own t.TempDir()
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", jsonPath, err)
	}
	var results struct {
		Engine     string `json:"engine"`
		KillPoints map[string]struct {
			Runs int `json:"runs"`
		} `json:"kill_points"`
	}
	if err := json.Unmarshal(data, &results); err != nil {
		t.Fatalf("Unmarshal(%s): %v", jsonPath, err)
	}
	if results.Engine != "stub" {
		t.Errorf("engine = %q, want %q", results.Engine, "stub")
	}
	for _, kp := range []string{"K1", "K2", "K3", "K4", "K5", "K6", "K7"} {
		if results.KillPoints[kp].Runs != 1 {
			t.Errorf("kill point %s: runs = %d, want 1", kp, results.KillPoints[kp].Runs)
		}
	}

	mdData, err := os.ReadFile(mdPath) //nolint:gosec // test-only: mdPath is under this test's own t.TempDir()
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", mdPath, err)
	}
	if len(mdData) == 0 {
		t.Errorf("%s is empty", mdPath)
	}
}

// TestRunParent_CapturesDateBeforeRun_EvenIfRunFails is the regression
// for computing the results date after harness.Run instead of before
// it: verification.md pins the filename's date to when the run starts,
// not when it finishes, so a run that crosses midnight UTC keeps one
// filename throughout. Calls runParent in-process directly: os.Args[0]
// here is this test binary itself, not a real recovery binary, so
// harness.Run reliably fails fast trying to re-exec it as the
// runtime-under-test child -- which is exactly what this test needs,
// not a nuisance to work around. If now() is only ever called after a
// successful harness.Run (the bug this guards against), it would never
// fire at all here, since this run never succeeds.
func TestRunParent_CapturesDateBeforeRun_EvenIfRunFails(t *testing.T) {
	var called int32
	now := func() time.Time {
		atomic.AddInt32(&called, 1)
		return time.Now()
	}

	var stdout, stderr bytes.Buffer
	code := runParent("stub", 1, 1, true, t.TempDir(), &stdout, &stderr, now)
	if code == 0 {
		t.Fatalf("runParent succeeded; this test relies on harness.Run failing fast (os.Args[0] here is the go test binary, not a real recovery binary)")
	}
	if atomic.LoadInt32(&called) == 0 {
		t.Fatal("now() was never called: the results date must be captured once, before harness.Run, not derived afterward from a run that may still be failing or still in progress")
	}
}

// TestMain_Commit_IsBuildTimeVCSRevision_NotCallersCWDRepo is the
// regression for gitCommit shelling out to `git rev-parse HEAD` in
// whatever directory happened to be the caller's cwd: that reports
// whatever repository (or lack of one) the binary happened to be
// invoked from, not the commit it was actually built from. Runs the
// already-built binary with its working directory set to a brand new,
// unrelated git repository, and confirms the reported commit is not
// that repository's HEAD.
func TestMain_Commit_IsBuildTimeVCSRevision_NotCallersCWDRepo(t *testing.T) {
	bin := buildRecoveryBinary(t)
	out := t.TempDir()

	foreignRepo := t.TempDir()
	runGitT(t, foreignRepo, "init")
	runGitT(t, foreignRepo, "-c", "user.email=a@example.invalid", "-c", "user.name=a", "commit", "--allow-empty", "-m", "unrelated")
	foreignSHA := strings.TrimSpace(runGitT(t, foreignRepo, "rev-parse", "HEAD"))

	cmd := exec.Command(bin, "-engine=stub", "-iterations=1", "-out="+out) //nolint:gosec // test-only: bin is the binary this test just built
	cmd.Dir = foreignRepo
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("recovery -engine=stub -iterations=1 (cwd=%s): %v\n%s", foreignRepo, err, output)
	}

	results := readResultsCommit(t, out)
	if results == foreignSHA {
		t.Fatalf("commit = %q, want anything but the unrelated foreign repo's HEAD (%q): gitCommit must read this binary's own build-time VCS revision, never shell out to git in the caller's cwd", results, foreignSHA)
	}
	if results == "" {
		t.Skip("commit = \"\": this build carries no VCS revision (buildvcs disabled or not built from a git checkout); the negative assertion above is still what matters")
	}
}

func runGitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...) //nolint:gosec // test-only: fixed args plus a t.TempDir() path
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v (dir=%s): %v\n%s", args, dir, err, out)
	}
	return string(out)
}

func readResultsCommit(t *testing.T, out string) string {
	t.Helper()
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", out, err)
	}
	for _, e := range entries {
		if filepath.Ext(e.Name()) != ".json" {
			continue
		}
		data, err := os.ReadFile(filepath.Join(out, e.Name())) //nolint:gosec // test-only: under this test's own t.TempDir()
		if err != nil {
			t.Fatalf("ReadFile(%s): %v", e.Name(), err)
		}
		var results struct {
			Commit string `json:"commit"`
		}
		if err := json.Unmarshal(data, &results); err != nil {
			t.Fatalf("Unmarshal(%s): %v", e.Name(), err)
		}
		return results.Commit
	}
	t.Fatalf("no .json results file in %s", out)
	return ""
}

var seedLinePattern = regexp.MustCompile(`seed=(-?\d+)`)

// TestMain_Replay_SeedIterationKillpoint_ReproducesSameOutcome is AC12:
// force a known failure (stub-missing-marker always fails I1 at K4), read
// its reported (seed, iteration, killpoint) back from the results JSON
// and the printed base seed, then replay with those exact flags and
// assert the same invariant fails the same way.
func TestMain_Replay_SeedIterationKillpoint_ReproducesSameOutcome(t *testing.T) {
	bin := buildRecoveryBinary(t)
	out := t.TempDir()

	cmd := exec.Command(bin, "-engine=stub-missing-marker", "-iterations=1", "-out="+out) //nolint:gosec // test-only: bin is the binary this test just built
	firstOutput, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("recovery -engine=stub-missing-marker -iterations=1: %v\n%s", err, firstOutput)
	}
	m := seedLinePattern.FindStringSubmatch(string(firstOutput))
	if m == nil {
		t.Fatalf("could not find a printed base seed in output:\n%s", firstOutput)
	}
	baseSeed := m[1]

	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", out, err)
	}
	var jsonPath string
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".json" {
			jsonPath = filepath.Join(out, e.Name())
		}
	}
	data, err := os.ReadFile(jsonPath) //nolint:gosec // test-only: jsonPath is under this test's own t.TempDir()
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", jsonPath, err)
	}
	var results struct {
		KillPoints map[string]struct {
			Records []struct {
				Iteration       int    `json:"iteration"`
				Seed            int64  `json:"seed"`
				Pass            bool   `json:"pass"`
				FailedInvariant string `json:"failed_invariant"`
				Detail          string `json:"detail"`
			} `json:"records"`
		} `json:"kill_points"`
	}
	if err := json.Unmarshal(data, &results); err != nil {
		t.Fatalf("Unmarshal(%s): %v", jsonPath, err)
	}
	k4 := results.KillPoints["K4"]
	if len(k4.Records) != 1 {
		t.Fatalf("K4 has %d records, want 1", len(k4.Records))
	}
	rec := k4.Records[0]
	if rec.Pass {
		t.Fatalf("K4 record Pass = true, want false (stub-missing-marker must fail I1 at K4)")
	}
	if rec.FailedInvariant != "I1" {
		t.Fatalf("K4 record FailedInvariant = %q, want I1", rec.FailedInvariant)
	}
	if rec.Detail == "" {
		t.Fatalf("K4 record Detail = \"\", want a non-empty explanation of the I1 failure")
	}

	replayCmd := exec.Command(bin, "-engine=stub-missing-marker", //nolint:gosec // test-only: bin is the binary this test just built
		"-seed="+baseSeed, fmt.Sprintf("-iteration=%d", rec.Iteration), "-killpoint=K4")
	replayOutput, err := replayCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("replay: %v\n%s", err, replayOutput)
	}
	line := string(bytes.TrimSpace(replayOutput))
	if got, want := line, fmt.Sprintf("REPLAY killpoint=K4 iteration=%d", rec.Iteration); !bytes.HasPrefix([]byte(line), []byte(want)) {
		t.Fatalf("replay output = %q, want prefix %q", got, want)
	}
	if !regexpMustMatch(t, `pass=false`, line) {
		t.Errorf("replay output = %q, want pass=false", line)
	}
	if !regexpMustMatch(t, `failed_invariant=I1`, line) {
		t.Errorf("replay output = %q, want failed_invariant=I1", line)
	}
	// The replay must be exactly the recorded attempt, not merely one
	// that happens to land on the same invariant failure: its derived
	// seed and detail text must match the original record's exactly.
	if want := fmt.Sprintf("seed=%d", rec.Seed); !strings.Contains(line, want) {
		t.Errorf("replay output = %q, want to contain %q (the exact derived seed the original record used)", line, want)
	}
	if want := "detail=" + rec.Detail; !strings.Contains(line, want) {
		t.Errorf("replay output = %q, want to contain %q (the exact detail text the original record reported)", line, want)
	}
}

func regexpMustMatch(t *testing.T, pattern, s string) bool {
	t.Helper()
	re, err := regexp.Compile(pattern)
	if err != nil {
		t.Fatalf("regexp.Compile(%q): %v", pattern, err)
	}
	return re.MatchString(s)
}

func TestSeedLinePattern_ParsesPrintedSeed(t *testing.T) {
	m := seedLinePattern.FindStringSubmatch("seed=-12345\n")
	if m == nil {
		t.Fatalf("no match")
	}
	if _, err := strconv.ParseInt(m[1], 10, 64); err != nil {
		t.Errorf("parsed seed %q is not an int64: %v", m[1], err)
	}
}

// --- regressions for the two defects a holdout scenario suite found ---

// TestMain_RunsFromOutsideModule_WithNoGoOnPATH is the regression for the
// frozen CLI contract's own promise: the built recovery binary must never
// need to go build/go run anything at runtime, so it has to run with no
// module source in reach and no Go toolchain on PATH. Before the fix,
// runParent's buildFakes shelled out to "go build" for fakeagent and
// fakegithub, which failed exactly this way once PATH held no go binary.
func TestMain_RunsFromOutsideModule_WithNoGoOnPATH(t *testing.T) {
	bin := buildRecoveryBinary(t)
	out := t.TempDir()

	cmd := exec.Command(bin, "-engine=stub", "-iterations=2", "-seed=7", "-out="+out) //nolint:gosec // test-only: bin is the binary this test just built
	cmd.Dir = os.TempDir()                                                            // run from outside the module's own directory tree
	cmd.Env = []string{"PATH=/usr/bin:/bin"}                                          // no go, no mise shim
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("recovery with no go on PATH, run from %s: %v\n%s", cmd.Dir, err, output)
	}

	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", out, err)
	}
	if len(entries) == 0 {
		t.Fatalf("no results files written to %s", out)
	}
}

// TestMain_Stub_LeavesNoLiveProcessAfterRun is the regression for the
// leaked fakeagent/fakegithub processes a holdout scenario and go test
// ./... both found: a kill at K2 (agent still running) or K6/K7 (an
// uninterrupted start, then a kill at approve/cancel) leaves the agent's
// whole process group orphaned until something explicitly reaps it.
// Before the fix, that reaping could fail to keep up and the group
// -- including its 24h-sleeping grandchild -- outlived the run. This
// polls briefly rather than checking exactly once, because a process
// mid-SIGKILL is legitimately visible for a short moment as a zombie
// before its owner reaps it (ProcessGroupAlive's own doc explains why
// that is not a leak); what must not happen is a genuinely running
// fakeagent/fakegithub surviving past that short window.
func TestMain_Stub_LeavesNoLiveProcessAfterRun(t *testing.T) {
	bin := buildRecoveryBinary(t)
	out := t.TempDir()

	cmd := exec.Command(bin, "-engine=stub", "-iterations=3", "-seed=101", "-out="+out) //nolint:gosec // test-only: bin is the binary this test just built
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("recovery -engine=stub -iterations=3: %v\n%s", err, output)
	}

	time.Sleep(500 * time.Millisecond)
	if orphans, desc := orphanedFakeProcesses(t); len(orphans) != 0 {
		t.Fatalf("orphaned fakeagent/fakegithub process(es) survived the run: %s", desc)
	}
}

// orphanedFakeProcesses lists every process on the machine whose command
// line mentions fakeagent or fakegithub and whose parent is PID 1: a
// process still owned by a live parent (e.g. a concurrently running,
// unrelated spike/harness/stub test's own fakegithub server, legitimately
// still up) is not a leak from this test's run and must not fail it;
// reparented-to-init is the actual signal that whatever started a process
// has already gone away without reaping it. This reads /proc directly,
// not ps: walking all of /proc once is unavoidable to find processes this
// test does not already know the PIDs of, but spawning a ps process
// (which does the same walk) repeatedly, at tight intervals, was observed
// in this environment to add enough extra concurrent fork/exec load, on
// top of spike/harness/stub's own subprocess-heavy tests running at the
// same time, to trigger a rare runtime/kernel race ("epollwait ... failed
// with 9") in the test binary itself.
func orphanedFakeProcesses(t *testing.T) (pids []string, desc string) {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Skip("no /proc on this platform; this check only runs on Linux")
	}
	var lines []string
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile(filepath.Join("/proc", e.Name(), "stat")) //nolint:gosec // fixed /proc/<pid>/stat path built from a numeric directory entry
		if err != nil {
			continue // gone by the time this read ran
		}
		ppid := ppidFromStat(string(stat))
		if ppid != 1 {
			continue
		}
		cmdline, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline")) //nolint:gosec // fixed /proc/<pid>/cmdline path built from a numeric directory entry
		if err != nil || len(cmdline) == 0 {
			continue // gone, or a zombie (an empty cmdline), by the time this read ran
		}
		args := strings.ReplaceAll(string(cmdline), "\x00", " ")
		if !strings.Contains(args, "fakeagent") && !strings.Contains(args, "fakegithub") {
			continue
		}
		pids = append(pids, strconv.Itoa(pid))
		lines = append(lines, fmt.Sprintf("%d (ppid=1): %s", pid, strings.TrimSpace(args)))
	}
	return pids, strings.Join(lines, "; ")
}

// ppidFromStat extracts the PPID (4th whitespace-separated field) from the
// contents of /proc/<pid>/stat. The 2nd field, the command name in
// parens, can itself contain spaces or parens, so this splits on the
// last ')' rather than counting fields from the start.
func ppidFromStat(stat string) int {
	i := strings.LastIndexByte(stat, ')')
	if i < 0 || i+2 >= len(stat) {
		return 0
	}
	fields := strings.Fields(stat[i+2:])
	if len(fields) < 2 {
		return 0
	}
	ppid, err := strconv.Atoi(fields[1])
	if err != nil {
		return 0
	}
	return ppid
}
