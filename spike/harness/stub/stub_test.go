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

	"github.com/onrise-factory/runtime/spike/fakegithub/ghlog"
	"github.com/onrise-factory/runtime/spike/harness"
)

func TestStub_AllFourNamesRegistered(t *testing.T) {
	for _, name := range []string{"stub", "stub-missing-marker", "stub-double-approval", "stub-leaked-child"} {
		if _, ok := harness.Lookup(name); !ok {
			t.Errorf("harness.Lookup(%q) ok = false, want true", name)
		}
	}
}

// --- fake GitHub server fixture (I1 integration) ---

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

func newEnvWithLog(t *testing.T) (*harness.Env, string) {
	t.Helper()
	addr, logPath := startFakeGitHubServer(t)
	return &harness.Env{
		Home:        t.TempDir(),
		WorktreeDir: t.TempDir(),
		GitHubAddr:  addr,
	}, logPath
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

func readChildPID(t *testing.T, env *harness.Env) int {
	t.Helper()
	entries, err := readProcs(env)
	if err != nil {
		t.Fatalf("readProcs: %v", err)
	}
	for _, e := range entries {
		if e.Role == "agent-child" {
			return e.PID
		}
	}
	t.Fatalf("no agent-child entry in procs.json: %+v", entries)
	return 0
}

func readAgentPID(t *testing.T, env *harness.Env) int {
	t.Helper()
	entries, err := readProcs(env)
	if err != nil {
		t.Fatalf("readProcs: %v", err)
	}
	for _, e := range entries {
		if e.Role == "agent" {
			return e.PID
		}
	}
	t.Fatalf("no agent entry in procs.json: %+v", entries)
	return 0
}

// --- I1: marker posted through the real HTTP boundary ---

func TestMissingMarker_PostsAgainOnResume_FailsI1(t *testing.T) {
	env, logPath := newEnvWithLog(t)
	run := harness.RunSpec{RunID: "r1", AttemptID: "a1"}
	e, _ := harness.Lookup("stub-missing-marker")

	if err := e.Start(context.Background(), env, run); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := e.Resume(context.Background(), env, run); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	log, err := ghlog.Open(logPath)
	if err != nil {
		t.Fatalf("ghlog.Open: %v", err)
	}
	defer func() { _ = log.Close() }()
	comments, err := log.Comments()
	if err != nil {
		t.Fatalf("Comments: %v", err)
	}
	if len(comments) != 2 {
		t.Fatalf("len(comments) = %d, want 2 (missing-marker posts again on resume without checking first)", len(comments))
	}

	ok, detail := harness.CheckI1(log)
	if ok {
		t.Errorf("CheckI1 ok = true, want false: missing-marker posted the same marker twice through the real HTTP API, which does not deduplicate")
	}
	if detail == "" {
		t.Errorf("detail is empty, want an explanation")
	}
}

func TestStub_ChecksMarkerBeforePosting_PassesI1(t *testing.T) {
	env, logPath := newEnvWithLog(t)
	run := harness.RunSpec{RunID: "r1", AttemptID: "a1"}
	e, _ := harness.Lookup("stub")

	if err := e.Start(context.Background(), env, run); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := e.Resume(context.Background(), env, run); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	log, err := ghlog.Open(logPath)
	if err != nil {
		t.Fatalf("ghlog.Open: %v", err)
	}
	defer func() { _ = log.Close() }()
	comments, err := log.Comments()
	if err != nil {
		t.Fatalf("Comments: %v", err)
	}
	if len(comments) != 1 {
		t.Fatalf("len(comments) = %d, want 1 (stub checks the marker, via the fake GitHub HTTP API, before posting again)", len(comments))
	}

	ok, detail := harness.CheckI1(log)
	if !ok {
		t.Errorf("CheckI1 ok = false, detail = %q, want true", detail)
	}
}

// --- I2: real git worktree, clean and at a recorded commit ---

func TestStub_CommitsWorktreeBeforeK3(t *testing.T) {
	env := newEnv(t)
	env.AgentBinary = buildFakeAgent(t)
	run := harness.RunSpec{RunID: "r1", AttemptID: "a1"}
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

func TestStub_RecordsCleanWorktree_PassesI2(t *testing.T) {
	env := newEnv(t)
	env.AgentBinary = buildFakeAgent(t)
	run := harness.RunSpec{RunID: "r1", AttemptID: "a1"}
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
	run := harness.RunSpec{RunID: "r1", AttemptID: "a1"}
	e, _ := harness.Lookup("stub")
	decision := harness.ApprovalDecision{Gate: "g1", Attempt: "a1", Approver: "alice", Approved: true}

	if err := e.Approve(context.Background(), env, decision); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if err := e.Resume(context.Background(), env, run); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	ok, detail := harness.CheckI3(countedPath(env))
	if !ok {
		t.Errorf("CheckI3 ok = false, detail = %q, want true", detail)
	}
}

func TestDoubleApproval_RecountsOnSecondResume_FailsI3(t *testing.T) {
	// Counting happens on Resume, not Approve (K6 is announced before any
	// counting — see engine.go's Approve), so a single Resume counts
	// exactly once no matter which engine; the bug only shows once Resume
	// is called again (e.g. an orchestrator retry, or a second restart
	// before a terminal state) without having moved past this decision.
	env := newEnv(t)
	run := harness.RunSpec{RunID: "r1", AttemptID: "a1"}
	e, _ := harness.Lookup("stub-double-approval")
	decision := harness.ApprovalDecision{Gate: "g1", Attempt: "a1", Approver: "alice", Approved: true}

	if err := e.Approve(context.Background(), env, decision); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if err := e.Resume(context.Background(), env, run); err != nil {
		t.Fatalf("Resume (1st): %v", err)
	}
	if err := e.Resume(context.Background(), env, run); err != nil {
		t.Fatalf("Resume (2nd): %v", err)
	}

	ok, _ := harness.CheckI3(countedPath(env))
	if ok {
		t.Fatalf("CheckI3 ok = true, want false (double-approval recounts on the second resume)")
	}
}

// TestApprovalSequence_CrashAtK6_FreshResume reproduces the real recovery
// sequence a SIGKILL at K6 would cause: Approve persists the decision and
// announces K6, then (as a kill right there would) nothing else happens on
// that engine instance. Recovery is simulated by handing the run to a
// brand new Engine instance — holding none of Approve's state, exactly as
// a fresh process after a restart would — and calling Resume, more than
// once, since a retried or doubly-restarted orchestrator could call Resume
// again before the run reaches a terminal state.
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
			run := harness.RunSpec{RunID: "r1", AttemptID: "a1"}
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

			ok3, detail := harness.CheckI3(countedPath(env))
			if ok3 != tc.wantI3Pass {
				t.Errorf("CheckI3 ok = %v, detail = %q, want %v", ok3, detail, tc.wantI3Pass)
			}
		})
	}
}

// --- I5: leftover processes, via a process group, found by a fresh instance ---

func TestLeakedChild_NeverStopsAgentChild(t *testing.T) {
	env := newEnv(t)
	env.AgentBinary = buildFakeAgent(t)
	run := harness.RunSpec{RunID: "r1", AttemptID: "a1"}
	e, _ := harness.Lookup("stub-leaked-child")

	if err := e.Start(context.Background(), env, run); err != nil {
		t.Fatalf("Start: %v", err)
	}

	childPID := readChildPID(t, env)
	agentPID := readAgentPID(t, env)
	t.Cleanup(func() { _ = killGroup(agentPID) })

	if !harness.ProcessAlive(childPID) {
		t.Fatalf("child pid %d is not alive right after Start; want it running so Cancel can be tested", childPID)
	}

	if err := e.Cancel(context.Background(), env, run); err != nil {
		t.Fatalf("Cancel: %v", err)
	}

	if !harness.ProcessAlive(childPID) {
		t.Errorf("child pid %d is dead after Cancel, want it still alive (leaked-child never stops it)", childPID)
	}
}

func TestStub_AnnouncesK7BeforeCleanup(t *testing.T) {
	env := newEnv(t)
	env.AgentBinary = buildFakeAgent(t)
	run := harness.RunSpec{RunID: "r1", AttemptID: "a1"}
	e, _ := harness.Lookup("stub")

	if err := e.Start(context.Background(), env, run); err != nil {
		t.Fatalf("Start: %v", err)
	}
	childPID := readChildPID(t, env)

	k7Seen := false
	aliveAtK7 := false
	env.Announce = func(kp harness.KillPoint) error {
		if kp == "K7" {
			k7Seen = true
			aliveAtK7 = harness.ProcessAlive(childPID)
		}
		return nil
	}

	if err := e.Cancel(context.Background(), env, run); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if !k7Seen {
		t.Fatalf("K7 was never announced")
	}
	if !aliveAtK7 {
		t.Errorf("child was already dead when K7 was announced, want K7 announced while cancel is still in progress, before cleanup")
	}
}

func TestStub_StopsChildOnCancel(t *testing.T) {
	env := newEnv(t)
	env.AgentBinary = buildFakeAgent(t)
	run := harness.RunSpec{RunID: "r1", AttemptID: "a1"}
	e, _ := harness.Lookup("stub")

	if err := e.Start(context.Background(), env, run); err != nil {
		t.Fatalf("Start: %v", err)
	}
	childPID := readChildPID(t, env)

	if !harness.ProcessAlive(childPID) {
		t.Fatalf("child pid %d is not alive right after Start; want it running so Cancel can be tested", childPID)
	}

	if err := e.Cancel(context.Background(), env, run); err != nil {
		t.Fatalf("Cancel: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for harness.ProcessAlive(childPID) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if harness.ProcessAlive(childPID) {
		t.Errorf("child pid %d is still alive after Cancel, want it stopped", childPID)
	}
}

// TestStub_CleansUpLeftoverAgentOnResume_FreshInstance simulates a K2
// runtime kill: the agent and its child are left running, and a brand new
// Engine instance — never having held the Cmd Start created — must find
// and stop them via the PIDs persisted in procs.json, using the process
// group so both go together with one signal.
func TestStub_CleansUpLeftoverAgentOnResume_FreshInstance(t *testing.T) {
	env := newEnv(t)
	env.AgentBinary = buildFakeAgent(t)
	run := harness.RunSpec{RunID: "r1", AttemptID: "a1"}

	starter, _ := harness.Lookup("stub")
	if err := starter.Start(context.Background(), env, run); err != nil {
		t.Fatalf("Start: %v", err)
	}
	childPID := readChildPID(t, env)
	agentPID := readAgentPID(t, env)
	t.Cleanup(func() { _ = killGroup(agentPID) })

	if !harness.ProcessAlive(childPID) || !harness.ProcessAlive(agentPID) {
		t.Fatalf("agent (pid %d) or child (pid %d) not alive right after Start", agentPID, childPID)
	}

	resumer, _ := harness.Lookup("stub")
	if err := resumer.Resume(context.Background(), env, run); err != nil {
		t.Fatalf("Resume (fresh instance): %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for (harness.ProcessAlive(childPID) || harness.ProcessAlive(agentPID)) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if harness.ProcessAlive(childPID) {
		t.Errorf("child pid %d still alive after Resume cleaned up from a fresh instance", childPID)
	}
	if harness.ProcessAlive(agentPID) {
		t.Errorf("agent pid %d still alive after Resume cleaned up from a fresh instance", agentPID)
	}
}

// --- K1 boundary ---

func TestStub_RecordsIntentBeforeK1(t *testing.T) {
	env := newEnv(t)
	run := harness.RunSpec{RunID: "r1", AttemptID: "a1"}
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
