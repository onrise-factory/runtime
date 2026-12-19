package stub

import (
	"context"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/spike/fakegithub/ghlog"
	"github.com/onrise-factory/runtime/spike/harness"
)

func TestCorrect_Registered(t *testing.T) {
	for _, name := range []string{"stub", "stub-missing-marker", "stub-double-approval", "stub-leaked-child"} {
		if _, ok := harness.Lookup(name); !ok {
			t.Errorf("harness.Lookup(%q) ok = false, want true", name)
		}
	}
}

func newEnv(t *testing.T) *harness.Env {
	t.Helper()
	return &harness.Env{
		Home:        t.TempDir(),
		WorktreeDir: t.TempDir(),
	}
}

func readComments(t *testing.T, env *harness.Env) []ghlog.CommentRecord {
	t.Helper()
	log, err := ghlog.Open(ghlogPath(env))
	if err != nil {
		t.Fatalf("ghlog.Open: %v", err)
	}
	defer func() { _ = log.Close() }()
	comments, err := log.Comments()
	if err != nil {
		t.Fatalf("Comments: %v", err)
	}
	return comments
}

func readApprovals(t *testing.T, env *harness.Env) []ghlog.ApprovalRecord {
	t.Helper()
	log, err := ghlog.Open(ghlogPath(env))
	if err != nil {
		t.Fatalf("ghlog.Open: %v", err)
	}
	defer func() { _ = log.Close() }()
	approvals, err := log.Approvals()
	if err != nil {
		t.Fatalf("Approvals: %v", err)
	}
	return approvals
}

func countMatching(approvals []ghlog.ApprovalRecord, gate, attempt, approver string) int {
	n := 0
	for _, a := range approvals {
		if a.Gate == gate && a.Attempt == attempt && a.Approver == approver {
			n++
		}
	}
	return n
}

func TestMissingMarker_PostsWithoutCheckingFirst(t *testing.T) {
	env := newEnv(t)
	run := harness.RunSpec{RunID: "r1", AttemptID: "a1"}
	engine := newMissingMarker()

	if err := engine.Start(context.Background(), env, run); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := engine.Resume(context.Background(), env, run); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	comments := readComments(t, env)
	if len(comments) != 2 {
		t.Fatalf("len(comments) = %d, want 2 (missing-marker posts again on resume without checking)", len(comments))
	}
	if comments[0].Marker == "" || comments[0].Marker != comments[1].Marker {
		t.Errorf("comments = %+v, want both to carry the same non-empty marker (an I1 violation)", comments)
	}
}

func TestCorrect_ChecksMarkerBeforePosting(t *testing.T) {
	env := newEnv(t)
	run := harness.RunSpec{RunID: "r1", AttemptID: "a1"}
	engine := newCorrect()

	if err := engine.Start(context.Background(), env, run); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := engine.Resume(context.Background(), env, run); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	comments := readComments(t, env)
	if len(comments) != 1 {
		t.Fatalf("len(comments) = %d, want 1 (correct stub checks the marker before posting again)", len(comments))
	}
}

func TestDoubleApproval_RecountsOnResume(t *testing.T) {
	env := newEnv(t)
	run := harness.RunSpec{RunID: "r1", AttemptID: "a1"}
	engine := newDoubleApproval()
	decision := harness.ApprovalDecision{Gate: "g1", Attempt: "a1", Approver: "alice", Approved: true}

	if err := engine.Approve(context.Background(), env, decision); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if err := engine.Resume(context.Background(), env, run); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	approvals := readApprovals(t, env)
	if got := countMatching(approvals, "g1", "a1", "alice"); got != 2 {
		t.Fatalf("approvals for g1/a1/alice = %d, want 2 (double-approval recounts on resume)", got)
	}
}

func TestCorrect_CountsApprovalOnce(t *testing.T) {
	env := newEnv(t)
	run := harness.RunSpec{RunID: "r1", AttemptID: "a1"}
	engine := newCorrect()
	decision := harness.ApprovalDecision{Gate: "g1", Attempt: "a1", Approver: "alice", Approved: true}

	if err := engine.Approve(context.Background(), env, decision); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if err := engine.Resume(context.Background(), env, run); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	approvals := readApprovals(t, env)
	if got := countMatching(approvals, "g1", "a1", "alice"); got != 1 {
		t.Fatalf("approvals for g1/a1/alice = %d, want 1 (correct stub counts once)", got)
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

func processAlive(pid int) bool {
	return syscall.Kill(pid, 0) == nil
}

func TestLeakedChild_NeverStopsAgentChild(t *testing.T) {
	env := newEnv(t)
	env.AgentBinary = buildFakeAgent(t)
	run := harness.RunSpec{RunID: "r1", AttemptID: "a1"}
	engine := newLeakedChild()

	if err := engine.Start(context.Background(), env, run); err != nil {
		t.Fatalf("Start: %v", err)
	}

	childPID := readChildPID(t, env)
	t.Cleanup(func() { _ = syscall.Kill(childPID, syscall.SIGKILL) })

	if !processAlive(childPID) {
		t.Fatalf("child pid %d is not alive right after Start; want it running so Cancel can be tested", childPID)
	}

	if err := engine.Cancel(context.Background(), env, run); err != nil {
		t.Fatalf("Cancel: %v", err)
	}

	if !processAlive(childPID) {
		t.Errorf("child pid %d is dead after Cancel, want it still alive (leaked-child never stops it)", childPID)
	}
}

func TestCorrect_StopsChildOnCancel(t *testing.T) {
	env := newEnv(t)
	env.AgentBinary = buildFakeAgent(t)
	run := harness.RunSpec{RunID: "r1", AttemptID: "a1"}
	engine := newCorrect()

	if err := engine.Start(context.Background(), env, run); err != nil {
		t.Fatalf("Start: %v", err)
	}

	childPID := readChildPID(t, env)

	if !processAlive(childPID) {
		t.Fatalf("child pid %d is not alive right after Start; want it running so Cancel can be tested", childPID)
	}

	if err := engine.Cancel(context.Background(), env, run); err != nil {
		t.Fatalf("Cancel: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for processAlive(childPID) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if processAlive(childPID) {
		t.Errorf("child pid %d is still alive after Cancel, want it stopped", childPID)
	}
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
