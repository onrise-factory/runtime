package dbos

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tdbos "github.com/dbos-inc/dbos-transact-golang/dbos"
	"github.com/onrise-factory/runtime/spike/harness"
)

// testEnv builds a fresh Env (home, worktree, a real fakeagent binary, a
// real fakegithub server) plus a recording Announce/Status, for in-process
// Engine method tests. It returns the Env, the recorded announce order (in
// call order), and the recorded status transitions.
type testEnv struct {
	env        *harness.Env
	announces  []string
	statuses   []string
	githubAddr string
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	home := t.TempDir()
	worktree := filepath.Join(home, "worktree")
	if err := os.MkdirAll(worktree, 0o750); err != nil {
		t.Fatalf("mkdir worktree: %v", err)
	}

	agentBin, err := harness.BuildBinary("github.com/onrise-factory/runtime/internal/testkit/fakeagent/cmd/fakeagent", t.TempDir())
	if err != nil {
		t.Fatalf("building fakeagent: %v", err)
	}
	githubBin, err := harness.BuildBinary("github.com/onrise-factory/runtime/internal/testkit/fakegithub/cmd/fakegithub", t.TempDir())
	if err != nil {
		t.Fatalf("building fakegithub: %v", err)
	}
	addr, stop := startTestFakeGitHub(t, githubBin, filepath.Join(home, "fakegithub.log.jsonl"))
	t.Cleanup(stop)

	te := &testEnv{githubAddr: addr}
	te.env = &harness.Env{
		Home:        home,
		WorktreeDir: worktree,
		AgentBinary: agentBin,
		GitHubAddr:  addr,
		Announce: func(kp harness.KillPoint) error {
			te.announces = append(te.announces, string(kp))
			return nil
		},
		Status: func(s string) error {
			te.statuses = append(te.statuses, s)
			return nil
		},
	}
	return te
}

func startTestFakeGitHub(t *testing.T, binary, logPath string) (addr string, stop func()) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserving a port: %v", err)
	}
	rawAddr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatalf("closing reserved listener: %v", err)
	}

	cmd := exec.Command(binary, "-addr="+rawAddr, "-log="+logPath) //nolint:gosec // binary and logPath are test-controlled paths, never external input
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting fakegithub: %v", err)
	}
	stop = func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }

	deadline := time.Now().Add(2 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		resp, err := http.Get("http://" + rawAddr + "/comments") //nolint:gosec // rawAddr is a loopback address this test just reserved
		if err == nil {
			_ = resp.Body.Close()
			return "http://" + rawAddr, stop
		}
		lastErr = err
		time.Sleep(10 * time.Millisecond)
	}
	stop()
	t.Fatalf("fakegithub at %s never came up: %v", rawAddr, lastErr)
	return "", nil
}

func TestDBOSEngine_RegisteredAsDbos(t *testing.T) {
	e, ok := harness.Lookup("dbos")
	if !ok {
		t.Fatal(`harness.Lookup("dbos") returned ok=false, want true`)
	}
	if e == nil {
		t.Fatal(`harness.Lookup("dbos") returned a nil Engine`)
	}
}

func TestNewContext_LaunchesCleanly(t *testing.T) {
	home := t.TempDir()

	ctx, cleanup, err := newContext(home)
	if err != nil {
		t.Fatalf("newContext(%q): %v", home, err)
	}
	defer cleanup()

	if err := ctx.Launch(); err != nil {
		t.Fatalf("Launch(): %v", err)
	}

	dbPath := filepath.Join(home, "dbos.sqlite")
	if _, err := os.Stat(dbPath); err != nil {
		t.Fatalf("expected %s to exist after Launch: %v", dbPath, err)
	}
}

func testRunSpec(id string) harness.RunSpec {
	return harness.RunSpec{RunID: "run-" + id, Step: "K5", AttemptID: id}
}

func TestStart_ReachesK5_ReturnsWithoutBlocking(t *testing.T) {
	te := newTestEnv(t)
	e := &dbosEngine{}
	run := testRunSpec("attempt-start-1")

	done := make(chan error, 1)
	go func() { done <- e.Start(context.Background(), te.env, run) }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Start: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Start did not return within 10s: it may be blocking on GetResult instead of the K5 signal")
	}

	wantAnnounce := []string{"K1", "K2", "K3", "K4", "K5"}
	if !stringSlicesEqual(te.announces, wantAnnounce) {
		t.Fatalf("announce order = %v, want %v", te.announces, wantAnnounce)
	}
	if len(te.statuses) == 0 || te.statuses[len(te.statuses)-1] != "waiting_approval" {
		t.Fatalf("statuses = %v, want the last one to be waiting_approval", te.statuses)
	}
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestResume_NoApprovalYet_StaysWaiting(t *testing.T) {
	te := newTestEnv(t)
	e := &dbosEngine{}
	run := testRunSpec("attempt-resume-1")

	if err := e.Start(context.Background(), te.env, run); err != nil {
		t.Fatalf("Start: %v", err)
	}

	te.announces = nil
	te.statuses = nil
	if err := e.Resume(context.Background(), te.env, run); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if len(te.statuses) == 0 || te.statuses[len(te.statuses)-1] != "waiting_approval" {
		t.Fatalf("statuses after Resume = %v, want the last one to be waiting_approval", te.statuses)
	}

	comments, err := getCommentsHTTP(te.githubAddr)
	if err != nil {
		t.Fatalf("getCommentsHTTP: %v", err)
	}
	if len(comments) != 1 {
		t.Fatalf("comments after Resume = %d, want exactly 1 (no duplicate post)", len(comments))
	}
}

func TestResume_ReplaysEarlierKillPoints_ButNoSecondAgentOrPost(t *testing.T) {
	te := newTestEnv(t)
	e := &dbosEngine{}
	run := testRunSpec("attempt-resume-2")

	if err := e.Start(context.Background(), te.env, run); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := e.Resume(context.Background(), te.env, run); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	comments, err := getCommentsHTTP(te.githubAddr)
	if err != nil {
		t.Fatalf("getCommentsHTTP: %v", err)
	}
	if len(comments) != 1 {
		t.Fatalf("comments after Start+Resume = %d, want exactly 1", len(comments))
	}

	entries, err := readProcs(te.env.Home)
	if err != nil {
		t.Fatalf("readProcs: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("procs entries = %+v, want exactly one agent spawn across Start+Resume", entries)
	}
}

func TestApprove_PersistsThenCountsThenAnnouncesK6(t *testing.T) {
	te := newTestEnv(t)
	e := &dbosEngine{}
	run := testRunSpec("attempt-approve-1")

	if err := e.Start(context.Background(), te.env, run); err != nil {
		t.Fatalf("Start: %v", err)
	}

	decision := harness.ApprovalDecision{Gate: "g1", Attempt: run.AttemptID, Approver: "alice", Approved: true}
	te.announces = nil
	if err := e.Approve(context.Background(), te.env, decision); err != nil {
		t.Fatalf("Approve: %v", err)
	}

	counted, err := harness.ApprovalCounted(te.env.Home, decision.Gate, decision.Attempt, decision.Approver)
	if err != nil {
		t.Fatalf("ApprovalCounted: %v", err)
	}
	if !counted {
		t.Fatal("ApprovalCounted = false after Approve, want true")
	}
	if len(te.announces) == 0 || te.announces[len(te.announces)-1] != "K6" {
		t.Fatalf("announces after Approve = %v, want the last one to be K6", te.announces)
	}
}

func TestApprove_ThenResume_WorkflowCompletes(t *testing.T) {
	te := newTestEnv(t)
	e := &dbosEngine{}
	run := testRunSpec("attempt-approve-2")

	if err := e.Start(context.Background(), te.env, run); err != nil {
		t.Fatalf("Start: %v", err)
	}
	decision := harness.ApprovalDecision{Gate: "g1", Attempt: run.AttemptID, Approver: "alice", Approved: true}
	if err := e.Approve(context.Background(), te.env, decision); err != nil {
		t.Fatalf("Approve: %v", err)
	}

	te.statuses = nil
	if err := e.Resume(context.Background(), te.env, run); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if len(te.statuses) == 0 || te.statuses[len(te.statuses)-1] != "succeeded" {
		t.Fatalf("statuses after post-approval Resume = %v, want the last one to be succeeded", te.statuses)
	}
}

func TestCancel_AnnouncesK7First_ThenStopsAgent(t *testing.T) {
	te := newTestEnv(t)
	e := &dbosEngine{}
	run := testRunSpec("attempt-cancel-1")

	if err := e.Start(context.Background(), te.env, run); err != nil {
		t.Fatalf("Start: %v", err)
	}

	te.announces = nil
	if err := e.Cancel(context.Background(), te.env, run); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if len(te.announces) == 0 || te.announces[0] != "K7" {
		t.Fatalf("announces after Cancel = %v, want the first one to be K7", te.announces)
	}

	entries, err := readProcs(te.env.Home)
	if err != nil {
		t.Fatalf("readProcs: %v", err)
	}
	for _, p := range entries {
		if harness.ProcessGroupAlive(p.PID) {
			t.Fatalf("process group %d is still alive after Cancel", p.PID)
		}
	}
}

func TestFullSmoke_RealSubprocess_K1(t *testing.T) {
	bin, err := harness.BuildBinary("github.com/onrise-factory/runtime/spike/cmd/recovery", t.TempDir())
	if err != nil {
		t.Fatalf("building recovery binary: %v", err)
	}
	out := t.TempDir()
	cmd := exec.Command(bin, "-engine=dbos", "-iterations=1", "-out="+out) //nolint:gosec // bin and out are test-controlled paths, never external input
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("recovery -engine=dbos -iterations=1: %v\n%s", err, output)
	}

	resultsPath := filepath.Join(out, fmt.Sprintf("dbos-%s.json", time.Now().UTC().Format("20060102")))
	data, err := os.ReadFile(resultsPath) //nolint:gosec // resultsPath is built from this test's own tmp dir and today's date, never external input
	if err != nil {
		t.Fatalf("reading results JSON: %v", err)
	}
	if len(data) == 0 {
		t.Fatal("results JSON is empty")
	}
}

// TestApprove_DeliveredTwiceAcrossProcessRestart_CountsOnce is a review
// finding: Approve must be idempotent per (gate, attempt, approver), per
// Engine.Approve's own godoc ("A decision already recorded as counted ...
// must never be recorded again, including on a later Resume for the same
// decision" -- spike/harness/engine.go:71-79). Each `approve` action is its
// own OS process in the real harness (spike/cmd/recovery's child dispatch),
// so two real subprocess calls with the same decision is a faithful model
// of "a repeated delivery across a process restart", not just two in-process
// calls sharing no accidental state.
func TestApprove_DeliveredTwiceAcrossProcessRestart_CountsOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	bin := buildTaggedBinary(t, nil, t.TempDir())
	f := newUpgradeFixture(t, "attempt-approve-twice")

	startArgs := f.base
	startArgs.action = "start"
	if err := runToKillPoint(ctx, bin, startArgs, "K5"); err != nil {
		t.Fatalf("start to K5: %v", err)
	}

	approveArgs := f.base
	approveArgs.action = "approve"
	approveArgs.gate = "g1"
	approveArgs.approver = "alice"
	approveArgs.approved = true

	if err := runToCompletion(ctx, bin, approveArgs); err != nil {
		t.Fatalf("first approve: %v", err)
	}
	// The exact same decision, delivered again, in its own fresh process
	// -- exactly as the harness's own docs.dbos.dev-independent guarantee
	// requires ("being delivered more than once is not itself a
	// violation, but counting it more than once is (I3)").
	if err := runToCompletion(ctx, bin, approveArgs); err != nil {
		t.Fatalf("second (repeated) approve: %v", err)
	}

	data, err := os.ReadFile(harness.CountedApprovalsPath(f.home)) //nolint:gosec // f.home is this test's own tmp dir, never external input
	if err != nil {
		t.Fatalf("reading counted approvals: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 1 || lines[0] == "" {
		t.Fatalf("counted_approvals.jsonl has %d line(s) after the same decision was delivered twice, want exactly 1:\n%s", len(lines), data)
	}
}

// TestResume_RealKillAtK5_ResumesWaitingWithoutRerunningSteps is a review
// finding: Engine.Start's godoc (spike/harness/engine.go:44-50) requires
// announcing K5 "once the run is waiting for approval", and Announce
// itself (spike/harness/killpoint.go:70-82) is the one call the harness
// can SIGKILL the runtime-under-test while blocked inside -- so a real
// kill at K5 lands exactly at the Announce(K5) call, before anything after
// it in program order has run. This test drives a real subprocess through
// a real SIGKILL at K5 (via the harness's own Announce/ack rendezvous, not
// an in-process call) and checks the two things that would be wrong if the
// kill ever landed somewhere that let earlier, already-completed steps
// re-run: the resumed process must itself report waiting_approval again
// (not silently finish or hang), and it must not have spawned a second
// agent or posted a second comment.
func TestResume_RealKillAtK5_ResumesWaitingWithoutRerunningSteps(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	bin := buildTaggedBinary(t, nil, t.TempDir())
	f := newUpgradeFixture(t, "attempt-k5-realkill")

	startArgs := f.base
	startArgs.action = "start"
	if err := runToKillPoint(ctx, bin, startArgs, "K5"); err != nil {
		t.Fatalf("start to K5 (real SIGKILL while blocked in Announce(K5)): %v", err)
	}

	// Review finding (round 2): assert from DBOS's own stored state --
	// not a log line, not a successful replay -- that the workflow was
	// genuinely in the receive wait at the moment of the kill.
	// "DBOS.sleep" is dbos-transact-golang@v1.11.0's own step checkpoint
	// for Recv's recorded wait deadline, committed before Recv's real
	// blocking wait begins (dbos/workflow.go:4400-4407, :4432-4439); its
	// presence here, read back from a fresh connection before resume
	// ever runs, is that proof.
	client, cleanupClient, err := newClient(f.home)
	if err != nil {
		t.Fatalf("newClient (reading DBOS's state after the kill): %v", err)
	}
	steps, err := tdbos.GetWorkflowSteps(client, f.base.attemptID, tdbos.WithStepsLoadOutput(false))
	cleanupClient()
	if err != nil {
		t.Fatalf("GetWorkflowSteps after the kill at K5: %v", err)
	}
	var sawSleepStep bool
	for _, s := range steps {
		if s.StepName == "DBOS.sleep" {
			sawSleepStep = true
		}
	}
	if !sawSleepStep {
		t.Fatalf("DBOS's own recorded steps after the kill at K5 = %+v, want a \"DBOS.sleep\" step: the workflow must already be in the receive wait, not merely about to call Recv, when K5's ack-wait is where the kill lands", steps)
	}

	resumeArgs := f.base
	resumeArgs.action = "resume"
	ap, err := startChildBinary(ctx, bin, resumeArgs)
	if err != nil {
		t.Fatalf("starting resume: %v", err)
	}
	var sawWaitingApproval bool
	for {
		ev, ok, everr := ap.Events.Next()
		if everr != nil {
			t.Fatalf("reading resume announcements: %v", everr)
		}
		if !ok {
			break
		}
		if ev.KillPoint != "" {
			if err := ap.Ack(); err != nil {
				t.Fatalf("acking resume's %s: %v", ev.KillPoint, err)
			}
			continue
		}
		if ev.Status == "waiting_approval" {
			sawWaitingApproval = true
		}
	}
	if err := ap.Wait(); err != nil {
		t.Fatalf("resume exited with error: %v", err)
	}
	if !sawWaitingApproval {
		t.Fatal("resume never reported waiting_approval: it should resume straight into the approval wait, the same state Start was killed at K5 trying to reach")
	}

	n, err := f.commentCountForMarker()
	if err != nil {
		t.Fatalf("commentCountForMarker: %v", err)
	}
	if n != 1 {
		t.Fatalf("comments for attempt marker = %d, want exactly 1 (no duplicate post from re-running the comment step across the real K5 kill)", n)
	}

	entries, err := readProcs(f.home)
	if err != nil {
		t.Fatalf("readProcs: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("procs entries = %+v, want exactly one agent spawn across the kill-at-K5/resume sequence (no re-run of the agent step)", entries)
	}
}
