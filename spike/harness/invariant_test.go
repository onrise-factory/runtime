package harness

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/spike/fakegithub/ghlog"
)

func openTestLog(t *testing.T) *ghlog.Log {
	t.Helper()
	path := filepath.Join(t.TempDir(), "gh.log.jsonl")
	log, err := ghlog.Open(path)
	if err != nil {
		t.Fatalf("ghlog.Open: %v", err)
	}
	t.Cleanup(func() { _ = log.Close() })
	return log
}

func TestCheckI1_DuplicateMarker_Fails(t *testing.T) {
	log := openTestLog(t)
	if err := log.Append("comment", ghlog.CommentRecord{ID: "c1", Body: "a", Marker: "m1"}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if err := log.Append("comment", ghlog.CommentRecord{ID: "c2", Body: "b", Marker: "m1"}); err != nil {
		t.Fatalf("Append: %v", err)
	}

	ok, detail := CheckI1(log)
	if ok {
		t.Fatalf("CheckI1 ok = true, want false")
	}
	if !containsAll(detail, "c1", "c2") {
		t.Errorf("detail = %q, want it to name both comment IDs c1 and c2", detail)
	}
}

func TestCheckI1_DuplicatePRBranch_Fails(t *testing.T) {
	log := openTestLog(t)
	if err := log.Append("pull_request", ghlog.PullRequestRecord{ID: "pr1", Branch: "feat/x"}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if err := log.Append("pull_request", ghlog.PullRequestRecord{ID: "pr2", Branch: "feat/x"}); err != nil {
		t.Fatalf("Append: %v", err)
	}

	ok, detail := CheckI1(log)
	if ok {
		t.Fatalf("CheckI1 ok = true, want false")
	}
	if !containsAll(detail, "pr1", "pr2") {
		t.Errorf("detail = %q, want it to name both pull request IDs pr1 and pr2", detail)
	}
}

func TestCheckI1_UniqueMarkersAndBranches_Passes(t *testing.T) {
	log := openTestLog(t)
	if err := log.Append("comment", ghlog.CommentRecord{ID: "c1", Marker: "m1"}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if err := log.Append("comment", ghlog.CommentRecord{ID: "c2", Marker: "m2"}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if err := log.Append("pull_request", ghlog.PullRequestRecord{ID: "pr1", Branch: "feat/x"}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if err := log.Append("pull_request", ghlog.PullRequestRecord{ID: "pr2", Branch: "feat/y"}); err != nil {
		t.Fatalf("Append: %v", err)
	}

	ok, detail := CheckI1(log)
	if !ok {
		t.Errorf("CheckI1 ok = false, detail = %q, want true", detail)
	}
}

func initGitRepo(t *testing.T) (dir, commit string) {
	t.Helper()
	dir = t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...) //nolint:gosec // test-only: fixed git subcommands against a t.TempDir() path
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	run("add", ".")
	run("commit", "-q", "-m", "initial")

	cmd := exec.Command("git", "-C", dir, "rev-parse", "HEAD") //nolint:gosec // test-only: fixed git subcommand against a t.TempDir() path
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("rev-parse: %v", err)
	}
	commit = string(out)
	for len(commit) > 0 && (commit[len(commit)-1] == '\n' || commit[len(commit)-1] == '\r') {
		commit = commit[:len(commit)-1]
	}
	return dir, commit
}

func TestCheckI2_WorktreeAtBaseCommit_Passes(t *testing.T) {
	dir, commit := initGitRepo(t)

	ok, detail := CheckI2(dir, commit, "deadbeef", false)
	if !ok {
		t.Errorf("CheckI2 ok = false, detail = %q, want true (worktree is at base commit)", detail)
	}
}

func TestCheckI2_WorktreeAtUnexpectedCommit_Fails(t *testing.T) {
	dir, commit := initGitRepo(t)

	ok, detail := CheckI2(dir, "basesha", "resultsha", false)
	if ok {
		t.Fatalf("CheckI2 ok = true, want false")
	}
	if !containsAll(detail, commit) {
		t.Errorf("detail = %q, want it to name the actual commit %q", detail, commit)
	}
}

func TestCheckI2_NeedsReconcile_PassesRegardlessOfCommit(t *testing.T) {
	dir, _ := initGitRepo(t)

	ok, detail := CheckI2(dir, "basesha", "resultsha", true)
	if !ok {
		t.Errorf("CheckI2 ok = false, detail = %q, want true (needs_reconcile)", detail)
	}
}

func TestCheckI3_ApproverCountedOnce_Passes(t *testing.T) {
	log := openTestLog(t)
	if err := log.Append("approval", ghlog.ApprovalRecord{Gate: "g1", Attempt: "a1", Approver: "alice", Approved: true}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if err := log.Append("approval", ghlog.ApprovalRecord{Gate: "g1", Attempt: "a2", Approver: "alice", Approved: true}); err != nil {
		t.Fatalf("Append: %v", err)
	}

	ok, detail := CheckI3(log)
	if !ok {
		t.Errorf("CheckI3 ok = false, detail = %q, want true", detail)
	}
}

func TestCheckI3_SameApproverTwiceForGateAttempt_Fails(t *testing.T) {
	log := openTestLog(t)
	if err := log.Append("approval", ghlog.ApprovalRecord{Gate: "g1", Attempt: "a1", Approver: "alice", Approved: true}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if err := log.Append("approval", ghlog.ApprovalRecord{Gate: "g1", Attempt: "a1", Approver: "alice", Approved: true}); err != nil {
		t.Fatalf("Append: %v", err)
	}

	ok, detail := CheckI3(log)
	if ok {
		t.Fatalf("CheckI3 ok = true, want false")
	}
	if !containsAll(detail, "g1", "a1", "alice") {
		t.Errorf("detail = %q, want it to name gate g1, attempt a1 and approver alice", detail)
	}
}

func TestCheckI4_RecoveredWithinThirtySeconds_Passes(t *testing.T) {
	ok, detail := CheckI4(10*time.Second, "waiting_approval")
	if !ok {
		t.Errorf("CheckI4 ok = false, detail = %q, want true", detail)
	}
}

func TestCheckI4_ElapsedOverThirtySeconds_NonTerminalStatus_Fails(t *testing.T) {
	ok, detail := CheckI4(31*time.Second, "queued")
	if ok {
		t.Fatalf("CheckI4 ok = true, want false")
	}
	if detail == "" {
		t.Errorf("detail is empty, want a human-readable explanation")
	}
}

func writeProcsJSON(t *testing.T, pids ...int) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "procs.json")
	type entry struct {
		PID int `json:"pid"`
	}
	entries := make([]entry, 0, len(pids))
	for _, pid := range pids {
		entries = append(entries, entry{PID: pid})
	}
	b, err := json.Marshal(entries)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	return path
}

func TestCheckI5_NoPIDsAlive_Passes(t *testing.T) {
	// A PID astronomically unlikely to be in use.
	path := writeProcsJSON(t, 999999)

	ok, detail := CheckI5(path)
	if !ok {
		t.Errorf("CheckI5 ok = false, detail = %q, want true", detail)
	}
}

func TestCheckI5_PIDStillAlive_Fails(t *testing.T) {
	path := writeProcsJSON(t, os.Getpid())

	ok, detail := CheckI5(path)
	if ok {
		t.Fatalf("CheckI5 ok = true, want false")
	}
	if detail == "" {
		t.Errorf("detail is empty, want a human-readable explanation naming the live PID")
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			return false
		}
	}
	return true
}
