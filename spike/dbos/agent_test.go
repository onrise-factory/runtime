package dbos

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/procs"
	"github.com/onrise-factory/runtime/spike/harness"
)

// buildFakeAgent builds the real fakeagent binary once per test, via
// harness.BuildBinary (already exported for exactly this use).
func buildFakeAgent(t *testing.T) string {
	t.Helper()
	bin, err := harness.BuildBinary("github.com/onrise-factory/runtime/internal/testkit/fakeagent/cmd/fakeagent", t.TempDir())
	if err != nil {
		t.Fatalf("building fakeagent: %v", err)
	}
	return bin
}

// recordingEnv wraps a *harness.Env whose Announce records, in order,
// every kill point it is called with.
func recordingEnv(t *testing.T, agentBinary string) (*harness.Env, *[]string) {
	t.Helper()
	home := t.TempDir()
	worktree := filepath.Join(home, "worktree")
	if err := os.MkdirAll(worktree, 0o750); err != nil {
		t.Fatalf("mkdir worktree: %v", err)
	}
	var order []string
	env := &harness.Env{
		Home:        home,
		WorktreeDir: worktree,
		AgentBinary: agentBinary,
		Announce: func(kp harness.KillPoint) error {
			order = append(order, string(kp))
			return nil
		},
		Status: func(string) error { return nil },
	}
	return env, &order
}

func TestRunAgentStep_SpawnsOneAgent_WritesProcsBeforeK2(t *testing.T) {
	agentBin := buildFakeAgent(t)
	env, order := recordingEnv(t, agentBin)

	if _, err := initWorktreeRepo(env.WorktreeDir); err != nil {
		t.Fatalf("initWorktreeRepo: %v", err)
	}
	baseCommit, err := runGit(env.WorktreeDir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse HEAD: %v", err)
	}

	resultCommit, err := runAgentStep(env, baseCommit)
	if err != nil {
		t.Fatalf("runAgentStep: %v", err)
	}
	if resultCommit == "" || resultCommit == baseCommit {
		t.Fatalf("resultCommit = %q, want a new commit distinct from base %q", resultCommit, baseCommit)
	}

	if got := *order; len(got) != 2 || got[0] != "K2" || got[1] != "K3" {
		t.Fatalf("announce order = %v, want [K2 K3]", got)
	}

	data, err := os.ReadFile(harness.ProcsPath(env.Home))
	if err != nil {
		t.Fatalf("reading procs.json: %v", err)
	}
	var entries []procEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatalf("unmarshal procs.json: %v", err)
	}
	if len(entries) != 1 || entries[0].Role != "agent" || entries[0].PID == 0 {
		t.Fatalf("procs.json entries = %+v, want exactly one agent entry with a non-zero PID", entries)
	}
	var recorded []struct {
		StartTime int64 `json:"start_time"`
	}
	if err := json.Unmarshal(data, &recorded); err != nil || len(recorded) != 1 || recorded[0].StartTime <= 0 {
		t.Fatalf("agent start-time identity missing from procs.json: %s (%v)", data, err)
	}
}

func TestStartAgent_ChildRecordsIndependentIdentity(t *testing.T) {
	env, _ := recordingEnv(t, buildFakeAgent(t))
	cmd, scanner, err := startAgent(env)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
		deadline := time.Now().Add(time.Second)
		for harness.ProcessGroupAlive(cmd.Process.Pid) && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if harness.ProcessGroupAlive(cmd.Process.Pid) {
			t.Errorf("owned agent group %d survived test teardown", cmd.Process.Pid)
		}
	}()
	childPID, err := awaitAction(scanner, "spawn_child")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(env.Home, fmt.Sprintf("child-%d.json", cmd.Process.Pid))
	deadline := time.Now().Add(2 * time.Second)
	var data []byte
	for time.Now().Before(deadline) {
		data, err = os.ReadFile(path) //nolint:gosec // private test home and owned agent PID
		if err == nil {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if err != nil {
		t.Fatalf("child %d did not record identity: %v", childPID, err)
	}
	var child procs.Identity
	if err := json.Unmarshal(data, &child); err != nil || child.PID != childPID || child.StartTime <= 0 || child.GroupID != cmd.Process.Pid {
		t.Fatalf("invalid child identity: %+v (%v)", child, err)
	}
}

func TestRunAgentStep_KillsAgentGroupBeforeReturning(t *testing.T) {
	agentBin := buildFakeAgent(t)
	env, _ := recordingEnv(t, agentBin)

	if _, err := initWorktreeRepo(env.WorktreeDir); err != nil {
		t.Fatalf("initWorktreeRepo: %v", err)
	}
	baseCommit, err := runGit(env.WorktreeDir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse HEAD: %v", err)
	}

	if _, err := runAgentStep(env, baseCommit); err != nil {
		t.Fatalf("runAgentStep: %v", err)
	}

	entries, err := readProcs(env.Home)
	if err != nil {
		t.Fatalf("readProcs: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("procs entries = %+v, want exactly one", entries)
	}
	if harness.ProcessGroupAlive(entries[0].PID) {
		t.Fatalf("process group %d is still alive after runAgentStep returned", entries[0].PID)
	}
}
