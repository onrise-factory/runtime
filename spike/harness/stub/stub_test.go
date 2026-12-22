package stub

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/procs"
	"github.com/onrise-factory/runtime/spike/harness"
)

func TestRunAgent_TrackingFailureStopsAndReapsSpawn(t *testing.T) {
	for _, failLookup := range []bool{false, true} {
		name := "recording"
		if failLookup {
			name = "lookup"
		}
		t.Run(name, func(t *testing.T) { testRunAgentTrackingFailure(t, failLookup) })
	}
}

func testRunAgentTrackingFailure(t *testing.T, failLookup bool) {
	home := t.TempDir()
	worktree := newWorktreeUnderHome(t, home)
	if !failLookup {
		if err := os.Mkdir(filepath.Join(home, "procs.json"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	wrapper := filepath.Join(home, "agent-wrapper")
	script := fmt.Sprintf("#!/bin/sh\nexec %q \"$@\" -child-sleep=5s\n", buildFakeAgent(t))
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil { //nolint:gosec // executable test fixture in a private temporary directory
		t.Fatal(err)
	}
	env := &harness.Env{Home: home, WorktreeDir: worktree, AgentBinary: wrapper}
	var started *exec.Cmd
	start := func(env *harness.Env) (*exec.Cmd, *bufio.Scanner, error) {
		cmd, scanner, err := startAgent(env)
		started = cmd
		return cmd, scanner, err
	}
	t.Cleanup(func() {
		if started != nil && started.ProcessState == nil {
			_ = syscall.Kill(-started.Process.Pid, syscall.SIGKILL)
			_ = started.Wait()
		}
	})
	lookup := procs.DefaultLookup
	if failLookup {
		lookup = func(int) (procs.Identity, error) { return procs.Identity{}, errors.New("injected lookup failure") }
	}
	if _, err := (&engine{}).runAgentWithStart(env, "", start, lookup); err == nil {
		t.Fatal("tracking failure was lost")
	}
	if started == nil {
		t.Fatal("agent was not started")
	}
	pid := started.Process.Pid
	if harness.ProcessGroupAlive(pid) {
		t.Fatalf("spawned group %d survived tracking failure", pid)
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("leader %d was not reaped: %v", pid, err)
	}
}

func TestStub_AllFourNamesRegistered(t *testing.T) {
	for _, name := range []string{"stub", "stub-missing-marker", "stub-double-approval", "stub-leaked-child"} {
		if _, ok := harness.Lookup(name); !ok {
			t.Errorf("harness.Lookup(%q) ok = false, want true", name)
		}
	}
}

// --- fake GitHub server fixture, shared with matrix_test.go ---

func buildFakeGitHubServer(t *testing.T) string {
	t.Helper()
	binPath := filepath.Join(t.TempDir(), "fakegithub")
	cmd := exec.Command("go", "build", "-o", binPath, "../../../internal/testkit/fakegithub/cmd/fakegithub") //nolint:gosec // test-only: fixed args plus a t.TempDir() path, no attacker-controlled input
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fakegithub: %v\n%s", err, out)
	}
	return binPath
}

func freeTestAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return addr
}

func waitUntilUp(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get("http://" + addr + "/comments") //nolint:gosec // addr is a loopback address this test reserved itself
		if err == nil {
			_ = resp.Body.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("fakegithub at %s never came up", addr)
}

// startFakeGitHubServer builds and starts a real fakegithub process bound
// to a free loopback port, so stub engines exercise the real HTTP boundary
// (not a direct, in-process write to the log) exactly as a genuine engine
// would. It returns the address to give to Env.GitHubAddr and the on-disk
// log path, which a test can open directly with ghlog.Open to run
// harness.CheckI1 against.
func startFakeGitHubServer(t *testing.T) (addr, logPath string) {
	t.Helper()
	binPath := buildFakeGitHubServer(t)
	addr = freeTestAddr(t)
	logPath = filepath.Join(t.TempDir(), "gh.log.jsonl")

	cmd := exec.Command(binPath, "-addr="+addr, "-log="+logPath) //nolint:gosec // test-only: binPath is the binary this test just built
	if err := cmd.Start(); err != nil {
		t.Fatalf("start fakegithub: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	waitUntilUp(t, addr)
	return "http://" + addr, logPath
}

// newWorktreeUnderHome returns a directory nested under home and creates
// it: confineToHome (see resetWorktreeTo) requires Env.WorktreeDir to sit
// strictly inside Env.Home, never a sibling of it.
func newWorktreeUnderHome(t *testing.T, home string) string {
	t.Helper()
	dir := filepath.Join(home, "worktree")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("MkdirAll(%s): %v", dir, err)
	}
	return dir
}

func newEnv(t *testing.T) *harness.Env {
	t.Helper()
	addr, _ := startFakeGitHubServer(t)
	home := t.TempDir()
	return &harness.Env{
		Home:        home,
		WorktreeDir: newWorktreeUnderHome(t, home),
		GitHubAddr:  addr,
	}
}

func buildFakeAgent(t *testing.T) string {
	t.Helper()
	binPath := filepath.Join(t.TempDir(), "fakeagent")
	cmd := exec.Command("go", "build", "-o", binPath, "../../../internal/testkit/fakeagent/cmd/fakeagent") //nolint:gosec // test-only: fixed args plus a t.TempDir() path, no attacker-controlled input
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fakeagent: %v\n%s", err, out)
	}
	return binPath
}

// --- K1/K3/K4 boundaries: what must already be on disk when each is announced ---

func TestStub_RecordsIntentBeforeK1(t *testing.T) {
	env := newEnv(t)
	run := harness.RunSpec{RunID: "r1", Step: "s1", AttemptID: "a1"}
	e, _ := harness.Lookup("stub")

	k1Seen := false
	intentExistedAtK1 := false
	env.Announce = func(kp harness.KillPoint) error {
		if kp == "K1" {
			k1Seen = true
			_, statErr := os.Stat(intentPath(env))
			intentExistedAtK1 = statErr == nil
		}
		return nil
	}

	if err := e.Start(context.Background(), env, run); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !k1Seen {
		t.Fatalf("K1 was never announced")
	}
	if !intentExistedAtK1 {
		t.Errorf("intent was not yet recorded when K1 was announced, want it recorded first")
	}
}

func TestStub_CommitsWorktreeBeforeK3(t *testing.T) {
	env := newEnv(t)
	env.AgentBinary = buildFakeAgent(t)
	t.Cleanup(func() { _ = cleanupLeftoverProcesses(env) })
	run := harness.RunSpec{RunID: "r1", Step: "s1", AttemptID: "a1"}
	e, _ := harness.Lookup("stub")

	k3Seen := false
	dirtyAtK3 := false
	env.Announce = func(kp harness.KillPoint) error {
		if kp == "K3" {
			k3Seen = true
			out, err := exec.Command("git", "-C", env.WorktreeDir, "status", "--porcelain").Output() //nolint:gosec // test-only: env.WorktreeDir is this test's own t.TempDir()
			if err != nil {
				t.Fatalf("git status: %v", err)
			}
			dirtyAtK3 = strings.TrimSpace(string(out)) != ""
		}
		return nil
	}

	if err := e.Start(context.Background(), env, run); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !k3Seen {
		t.Fatalf("K3 was never announced")
	}
	if dirtyAtK3 {
		t.Errorf("worktree was still dirty when K3 was announced, want the agent's edit already committed by then")
	}
}

func TestStub_MarksPostedAfterK4(t *testing.T) {
	env := newEnv(t)
	run := harness.RunSpec{RunID: "r1", Step: "s1", AttemptID: "a1"}
	e, _ := harness.Lookup("stub")

	k4Seen := false
	postedAtK4 := false
	env.Announce = func(kp harness.KillPoint) error {
		if kp == "K4" {
			k4Seen = true
			posted, err := isPosted(env)
			if err != nil {
				t.Fatalf("isPosted: %v", err)
			}
			postedAtK4 = posted
		}
		return nil
	}

	if err := e.Start(context.Background(), env, run); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if !k4Seen {
		t.Fatalf("K4 was never announced")
	}
	if postedAtK4 {
		t.Errorf("posted flag was already set when K4 was announced, want it set only after K4 (that gap is what a kill at K4 exposes)")
	}
}

// --- I2: real git worktree, clean and at a recorded commit ---

func TestStub_RecordsCleanWorktree_PassesI2(t *testing.T) {
	env := newEnv(t)
	env.AgentBinary = buildFakeAgent(t)
	t.Cleanup(func() { _ = cleanupLeftoverProcesses(env) })
	run := harness.RunSpec{RunID: "r1", Step: "s1", AttemptID: "a1"}
	e, _ := harness.Lookup("stub")

	if err := e.Start(context.Background(), env, run); err != nil {
		t.Fatalf("Start: %v", err)
	}

	base, result, err := LoadCommits(env)
	if err != nil {
		t.Fatalf("LoadCommits: %v", err)
	}
	if base == "" || result == "" {
		t.Fatalf("LoadCommits returned base=%q result=%q, want both non-empty", base, result)
	}

	ok, detail := harness.CheckI2(env.WorktreeDir, base, result, false)
	if !ok {
		t.Errorf("CheckI2 ok = false, detail = %q, want true", detail)
	}
}

// --- I3: counted-approvals record, not the delivery log ---

func TestStub_CountsApprovalOnce_PassesI3(t *testing.T) {
	env := newEnv(t)
	run := harness.RunSpec{RunID: "r1", Step: "s1", AttemptID: "a1"}
	e, _ := harness.Lookup("stub")
	decision := harness.ApprovalDecision{Gate: "g1", Attempt: "a1", Approver: "alice", Approved: true}

	if err := e.Approve(context.Background(), env, decision); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if err := e.Resume(context.Background(), env, run); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	ok, detail := harness.CheckI3(env.Home)
	if !ok {
		t.Errorf("CheckI3 ok = false, detail = %q, want true", detail)
	}
}

func TestDoubleApproval_CountsAgainOnResume_FailsI3(t *testing.T) {
	// Approve already counts the decision once (before announcing K6);
	// double-approval's bug is that it counts again, unconditionally, the
	// very next time anything applies the same persisted decision -- a
	// single Resume is enough to show it.
	env := newEnv(t)
	run := harness.RunSpec{RunID: "r1", Step: "s1", AttemptID: "a1"}
	e, _ := harness.Lookup("stub-double-approval")
	decision := harness.ApprovalDecision{Gate: "g1", Attempt: "a1", Approver: "alice", Approved: true}

	if err := e.Approve(context.Background(), env, decision); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if err := e.Resume(context.Background(), env, run); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	ok, _ := harness.CheckI3(env.Home)
	if ok {
		t.Fatalf("CheckI3 ok = true, want false (double-approval recounts on resume)")
	}
}

// TestApprovalSequence_CrashAtK6_FreshResume reproduces the real recovery
// sequence a SIGKILL right at K6 would cause: Approve persists and counts
// the decision, then (as a kill right there would) nothing else happens on
// that engine instance. Recovery is simulated by handing the run to brand
// new Engine instances -- holding none of Approve's state, exactly as a
// fresh process after a restart would -- calling Resume more than once,
// since a retried or doubly-restarted orchestrator could call Resume again
// before the run reaches a terminal state.
func TestApprovalSequence_CrashAtK6_FreshResume(t *testing.T) {
	cases := []struct {
		name       string
		wantI3Pass bool
	}{
		{"stub", true},
		{"stub-double-approval", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newEnv(t)
			run := harness.RunSpec{RunID: "r1", Step: "s1", AttemptID: "a1"}
			decision := harness.ApprovalDecision{Gate: "g1", Attempt: "a1", Approver: "alice", Approved: true}

			approveEngine, ok := harness.Lookup(tc.name)
			if !ok {
				t.Fatalf("Lookup(%q) not found", tc.name)
			}
			if err := approveEngine.Approve(context.Background(), env, decision); err != nil {
				t.Fatalf("Approve: %v", err)
			}

			resumer1, _ := harness.Lookup(tc.name)
			if err := resumer1.Resume(context.Background(), env, run); err != nil {
				t.Fatalf("Resume (1st, fresh instance): %v", err)
			}

			resumer2, _ := harness.Lookup(tc.name)
			if err := resumer2.Resume(context.Background(), env, run); err != nil {
				t.Fatalf("Resume (2nd, fresh instance): %v", err)
			}

			ok3, detail := harness.CheckI3(env.Home)
			if ok3 != tc.wantI3Pass {
				t.Errorf("CheckI3 ok = %v, detail = %q, want %v", ok3, detail, tc.wantI3Pass)
			}
		})
	}
}

// --- resetWorktreeTo confinement ---

// initWorktreeWithMarker makes dir a one-commit git repo (like
// initWorktreeRepo) and leaves one untracked file in it, so a test can
// tell whether a later resetWorktreeTo actually ran `git clean -fd`
// against dir (which would delete the marker) or correctly refused to.
func initWorktreeWithMarker(t *testing.T, dir string) (commit string) {
	t.Helper()
	commit, err := initWorktreeRepo(dir)
	if err != nil {
		t.Fatalf("initWorktreeRepo(%s): %v", dir, err)
	}
	marker := filepath.Join(dir, "untouched.txt")
	if err := os.WriteFile(marker, []byte("do not touch"), 0o600); err != nil {
		t.Fatalf("WriteFile(%s): %v", marker, err)
	}
	return commit
}

func assertMarkerUntouched(t *testing.T, dir string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "untouched.txt")) //nolint:gosec // test-only: dir is this test's own t.TempDir()
	if err != nil || string(data) != "do not touch" {
		t.Errorf("untracked file was touched despite resetWorktreeTo refusing: err=%v data=%q", err, data)
	}
}

func TestResetWorktreeTo_RefusesPathOutsideHome(t *testing.T) {
	home := t.TempDir()
	outside := t.TempDir() // a sibling of home, not nested inside it
	commit := initWorktreeWithMarker(t, outside)

	if err := resetWorktreeTo(outside, home, commit); err == nil {
		t.Fatalf("resetWorktreeTo did not refuse a worktree outside home")
	}
	assertMarkerUntouched(t, outside)
}

func TestResetWorktreeTo_RefusesSymlinkEscape(t *testing.T) {
	home := t.TempDir()
	outside := t.TempDir()
	commit := initWorktreeWithMarker(t, outside)

	link := filepath.Join(home, "worktree")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	if err := resetWorktreeTo(link, home, commit); err == nil {
		t.Fatalf("resetWorktreeTo did not refuse a symlink escaping home")
	}
	assertMarkerUntouched(t, outside)
}

func TestResetWorktreeTo_AllowsWorktreeProperlyInsideHome(t *testing.T) {
	home := t.TempDir()
	worktree := newWorktreeUnderHome(t, home)
	commit, err := initWorktreeRepo(worktree)
	if err != nil {
		t.Fatalf("initWorktreeRepo: %v", err)
	}

	if err := resetWorktreeTo(worktree, home, commit); err != nil {
		t.Fatalf("resetWorktreeTo refused a worktree properly inside home: %v", err)
	}
}

// TestRecordIntent_EmptyEnvHome_ErrorsAndWritesNothingToCWD is the
// regression for validEnvHome: filepath.Join("", "intent.json") is just
// "intent.json", relative to the process's working directory, not an
// error -- so recordIntent/recordCommits with an empty env.Home used to
// silently write intent.json/commits.json into the package directory.
// t.Chdir moves this test's own working directory into a fresh
// t.TempDir() first (never removing anything by a fixed relative path,
// here or in cleanup, so a real file sitting at one of these names
// elsewhere can never be mistaken for this test's own leftover and
// deleted): the assertion is that the directory stays empty, not that
// particular names are absent from it. t.Chdir is incompatible with
// t.Parallel, so this test must stay (and must remain) non-parallel.
func TestRecordIntent_EmptyEnvHome_ErrorsAndWritesNothingToCWD(t *testing.T) {
	t.Chdir(t.TempDir())

	env := &harness.Env{Home: ""}
	if err := recordIntent(env, harness.RunSpec{RunID: "r1", Step: "s1", AttemptID: "a1"}); err == nil {
		t.Fatal("recordIntent with empty env.Home = nil error, want an error")
	}
	if err := recordCommits(env, "base", "result"); err == nil {
		t.Fatal("recordCommits with empty env.Home = nil error, want an error")
	}

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd: %v", err)
	}
	entries, err := os.ReadDir(cwd)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", cwd, err)
	}
	if len(entries) != 0 {
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		t.Errorf("recordIntent/recordCommits left %d entries in the working directory, want none: %v", len(entries), names)
	}
}

// TestWrapKillErr_NilPassesThrough confirms the diagnostic wrapper added
// to killGroup/cleanupLeftoverProcesses never turns a nil error (the
// ESRCH-tolerant, no-op success case killGroup already filters for) into
// a non-nil one.
func TestWrapKillErr_NilPassesThrough(t *testing.T) {
	if err := wrapKillErr(nil, 4242); err != nil {
		t.Fatalf("wrapKillErr(nil, ...) = %v, want nil", err)
	}
}

// TestWrapKillErr_AnnotatesWithoutLosingUnderlyingError is a fixture-only
// (no real signal sent) regression for the stub-missing-marker/K2
// "Resume (fresh instance): operation not permitted" CI failure: a bare
// EPERM out of cleanupLeftoverProcesses gave no way to tell which
// recorded pgid it came from. wrapKillErr must add that context while
// still satisfying errors.Is against the original syscall error, and
// must still propagate the failure -- never swallow it -- so an
// uncertain cleanup still fails closed instead of silently continuing
// Resume as though the leftover process were confirmed gone.
func TestWrapKillErr_AnnotatesWithoutLosingUnderlyingError(t *testing.T) {
	err := wrapKillErr(syscall.EPERM, 4242)
	if err == nil {
		t.Fatal("wrapKillErr(syscall.EPERM, ...) = nil, want a non-nil error")
	}
	if !errors.Is(err, syscall.EPERM) {
		t.Fatalf("wrapKillErr(%v) does not wrap the underlying error via errors.Is: %v", syscall.EPERM, err)
	}
	if !strings.Contains(err.Error(), "4242") || !strings.Contains(err.Error(), "operation not permitted") {
		t.Errorf("wrapKillErr message %q missing pgid or the underlying error text", err.Error())
	}
}
