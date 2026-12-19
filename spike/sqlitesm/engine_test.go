package sqlitesm

import (
	"context"
	"database/sql"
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

var testAgentBinary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "sqlitesm-test-bin-")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	testAgentBinary, err = harness.BuildBinary("github.com/onrise-factory/runtime/internal/testkit/fakeagent/cmd/fakeagent", dir)
	if err != nil {
		panic(err)
	}

	os.Exit(m.Run())
}

// startFakeGitHubWithLog starts a real fakegithub server for this test,
// returning its base URL and its on-disk log path. Built fresh per test
// rather than shared, mirroring spike/harness/run_test.go's own
// binary-building pattern but at the package level (no access to
// harness's unexported helpers here).
func startFakeGitHubWithLog(t *testing.T) (addr, logPath string) {
	t.Helper()
	dir := t.TempDir()
	bin, err := harness.BuildBinary("github.com/onrise-factory/runtime/internal/testkit/fakegithub/cmd/fakegithub", dir)
	if err != nil {
		t.Fatalf("building fakegithub: %v", err)
	}

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserving port: %v", err)
	}
	rawAddr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatalf("closing reserved listener: %v", err)
	}

	logPath = filepath.Join(dir, "fakegithub.log.jsonl")
	cmd := exec.Command(bin, "-addr="+rawAddr, "-log="+logPath) //nolint:gosec // bin is a freshly built test binary; rawAddr/logPath are test-controlled
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting fakegithub: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get("http://" + rawAddr + "/comments") //nolint:gosec // rawAddr is a loopback address this test just reserved
		if err == nil {
			_ = resp.Body.Close()
			return "http://" + rawAddr, logPath
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("fakegithub at %s never came up", rawAddr)
	return "", ""
}

func testEnv(t *testing.T) *harness.Env {
	t.Helper()
	home := t.TempDir()
	worktree := filepath.Join(home, "worktree")
	if err := os.MkdirAll(worktree, 0o750); err != nil {
		t.Fatalf("mkdir worktree: %v", err)
	}
	addr, _ := startFakeGitHubWithLog(t)
	return &harness.Env{
		Home:        home,
		GitHubAddr:  addr,
		AgentBinary: testAgentBinary,
		WorktreeDir: worktree,
		Announce:    func(harness.KillPoint) error { return nil },
		Status:      func(string) error { return nil },
	}
}

// TestEngine_Start_RecordsIntentRunsAgentRecordsResult is this slice's
// first failing test (plan.md Slice 2): Start must record the attempt's
// intent (base commit), run the agent, and record a non-empty result
// commit matching the engine-neutral commits file, leaving no leaked
// agent process behind (I5).
func TestEngine_Start_RecordsIntentRunsAgentRecordsResult(t *testing.T) {
	env := testEnv(t)
	run := harness.RunSpec{RunID: "run-1", Step: "K1", AttemptID: "attempt-1"}

	e := &engine{}
	if err := e.Start(context.Background(), env, run); err != nil {
		t.Fatalf("Start: %v", err)
	}

	db, err := openDB(env.Home)
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer func() { _ = db.Close() }()

	var base, result string
	if err := db.QueryRow(`SELECT base_commit, result_commit FROM attempts WHERE attempt_id = ?`, run.AttemptID).Scan(&base, &result); err != nil {
		t.Fatalf("querying attempts row: %v", err)
	}
	if base == "" {
		t.Errorf("base_commit is empty, want a recorded base commit")
	}
	if result == "" {
		t.Errorf("result_commit is empty, want a recorded result commit")
	}

	loadedBase, loadedResult, err := harness.LoadCommits(env.Home)
	if err != nil {
		t.Fatalf("LoadCommits: %v", err)
	}
	if loadedBase != base || loadedResult != result {
		t.Errorf("LoadCommits = (%q, %q), want (%q, %q)", loadedBase, loadedResult, base, result)
	}

	if ok, detail := harness.CheckI5(harness.ProcsPath(env.Home)); !ok {
		t.Errorf("CheckI5 failed: %s", detail)
	}
}

func scanAttempt(t *testing.T, db *sql.DB, attemptID string) (posted int, status string) {
	t.Helper()
	if err := db.QueryRow(`SELECT posted, status FROM attempts WHERE attempt_id = ?`, attemptID).Scan(&posted, &status); err != nil {
		t.Fatalf("querying attempts row: %v", err)
	}
	return posted, status
}

// TestEngine_Approve_CountsExactlyOnceAcrossResume is Slice 3's first
// failing test: Start to completion, Approve once, then Resume again with
// the same RunSpec (simulating a second delivery/resume of the same
// decision); the decision must be counted exactly once (I3).
func TestEngine_Approve_CountsExactlyOnceAcrossResume(t *testing.T) {
	env := testEnv(t)
	run := harness.RunSpec{RunID: "run-2", Step: "K6", AttemptID: "attempt-2"}
	e := &engine{}

	if err := e.Start(context.Background(), env, run); err != nil {
		t.Fatalf("Start: %v", err)
	}

	db, err := openDB(env.Home)
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	posted, statusAfterStart := scanAttempt(t, db, run.AttemptID)
	if posted != 1 {
		t.Errorf("posted = %d, want 1 after Start", posted)
	}
	if statusAfterStart != "waiting_approval" {
		t.Errorf("status = %q, want waiting_approval after Start", statusAfterStart)
	}
	_ = db.Close()

	decision := harness.ApprovalDecision{Gate: "g1", Attempt: run.AttemptID, Approver: "alice", Approved: true}
	if err := e.Approve(context.Background(), env, decision); err != nil {
		t.Fatalf("Approve: %v", err)
	}

	if err := e.Resume(context.Background(), env, run); err != nil {
		t.Fatalf("Resume (second delivery): %v", err)
	}

	counted, err := harness.ApprovalCounted(env.Home, decision.Gate, decision.Attempt, decision.Approver)
	if err != nil {
		t.Fatalf("ApprovalCounted: %v", err)
	}
	if !counted {
		t.Errorf("ApprovalCounted = false, want true")
	}

	data, err := os.ReadFile(harness.CountedApprovalsPath(env.Home))
	if err != nil {
		t.Fatalf("reading counted approvals file: %v", err)
	}
	lines := 0
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line != "" {
			lines++
		}
	}
	if lines != 1 {
		t.Errorf("counted_approvals.jsonl has %d lines, want exactly 1", lines)
	}
}
