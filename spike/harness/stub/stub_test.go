package stub

import (
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/spike/harness"
)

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
	cmd := exec.Command("go", "build", "-o", binPath, "../../fakegithub") //nolint:gosec // test-only: fixed args plus a t.TempDir() path, no attacker-controlled input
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

func newEnv(t *testing.T) *harness.Env {
	t.Helper()
	addr, _ := startFakeGitHubServer(t)
	return &harness.Env{
		Home:        t.TempDir(),
		WorktreeDir: t.TempDir(),
		GitHubAddr:  addr,
	}
}

func buildFakeAgent(t *testing.T) string {
	t.Helper()
	binPath := filepath.Join(t.TempDir(), "fakeagent")
	cmd := exec.Command("go", "build", "-o", binPath, "../../fakeagent") //nolint:gosec // test-only: fixed args plus a t.TempDir() path, no attacker-controlled input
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
