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

// TestEngine_Resume_NeverMovesApprovedOrCompletedBackward is the
// regression test for review-fix round 2's issue 1: once a decision has
// reached an attempt, Resume must never move it backward. postComment
// used to unconditionally reset status to waiting_approval and
// re-announce K5 regardless of how far the attempt had already
// progressed -- so resuming an attempt already approved (but not yet
// finalized, the K6-kill window) or fully completed falsely reported it
// as waiting for approval again. Covers both: an attempt already
// completed by a normal Approve call, and one forced back to "approved,
// finalize_ran=0" (the state a real K6 kill leaves, reproduced directly
// here since the default build's Approve finishes synchronously).
//
// It also asserts env.Status is still called with one of
// spike/harness's recognized recovered-run values (I4Timeout.md's
// "running"/"waiting_approval"/.../"succeeded" set, never "approved" or
// "completed" -- sqlitesm-only values the harness's CheckI4 does not
// recognize): the naive fix for the backward-movement bug was to simply
// stop reporting anything in this branch, which left CheckI4 waiting its
// full 30-second timeout on every K6 resume instead of seeing an
// immediate recovered status, as it did (if by accident, via the very
// call this test is guarding) before the backward-movement bug was
// fixed.
func TestEngine_Resume_NeverMovesApprovedOrCompletedBackward(t *testing.T) {
	for _, tc := range []struct {
		name       string
		seedStatus string // "" to leave the state a real Approve call reached
	}{
		{name: "already completed"},
		{name: "approved but not finalized", seedStatus: "approved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := testEnv(t)
			var announced []string
			env.Announce = func(kp harness.KillPoint) error {
				announced = append(announced, string(kp))
				return nil
			}
			var reportedStatuses []string
			env.Status = func(s string) error {
				reportedStatuses = append(reportedStatuses, s)
				return nil
			}

			run := harness.RunSpec{RunID: "run-back", Step: "K6", AttemptID: "attempt-back-" + tc.name}
			e := &engine{}

			if err := e.Start(context.Background(), env, run); err != nil {
				t.Fatalf("Start: %v", err)
			}

			decision := harness.ApprovalDecision{Gate: "g1", Attempt: run.AttemptID, Approver: "alice", Approved: true}
			if err := e.Approve(context.Background(), env, decision); err != nil {
				t.Fatalf("Approve: %v", err)
			}

			db, err := openDB(env.Home)
			if err != nil {
				t.Fatalf("openDB: %v", err)
			}
			if tc.seedStatus != "" {
				if err := withImmediateTx(db, func(tx *sql.Tx) error {
					_, err := tx.Exec(`UPDATE attempts SET status = ?, finalize_ran = 0 WHERE attempt_id = ?`, tc.seedStatus, run.AttemptID)
					return err
				}); err != nil {
					t.Fatalf("seeding status: %v", err)
				}
			}
			_, statusBefore := scanAttempt(t, db, run.AttemptID)
			_ = db.Close()

			announced = nil        // only count announcements Resume itself makes
			reportedStatuses = nil // only count statuses Resume itself reports

			if err := e.Resume(context.Background(), env, run); err != nil {
				t.Fatalf("Resume: %v", err)
			}

			db2, err := openDB(env.Home)
			if err != nil {
				t.Fatalf("openDB: %v", err)
			}
			defer func() { _ = db2.Close() }()
			_, statusAfter := scanAttempt(t, db2, run.AttemptID)

			if statusAfter != "completed" {
				t.Errorf("status after Resume = %q, want %q (before Resume: %q)", statusAfter, "completed", statusBefore)
			}
			for _, kp := range announced {
				if kp == "K5" {
					t.Errorf("Resume re-announced K5 for an attempt already past waiting_approval (before Resume: %q)", statusBefore)
				}
			}

			recognized := map[string]bool{
				"running": true, "waiting_approval": true, "needs_reconcile": true,
				"blocked": true, "succeeded": true, "failed": true, "cancelled": true,
			}
			sawRecognized := false
			for _, s := range reportedStatuses {
				if recognized[s] {
					sawRecognized = true
				}
				if s == "approved" || s == "completed" {
					t.Errorf("env.Status reported %q, which spike/harness's CheckI4 does not recognize as recovered", s)
				}
			}
			if !sawRecognized {
				t.Errorf("Resume reported statuses %v, want at least one of CheckI4's recognized recovered values (e.g. running/succeeded) -- otherwise CheckI4 always burns its full 30s timeout on this resume", reportedStatuses)
			}
		})
	}
}

// TestEngine_DefaultBuild_OnlyAnnouncesPublicKillPoints is the regression
// test for review-fix round 3: the test-only kill point this package
// uses to land a real SIGKILL between finalize's comment and
// runPostApprovalStep's finalize_ran commit (see finalize_v1.go's doc)
// must never be reachable from the default (untagged) build -- not from
// a fresh Approve, and not from a Resume after a K6 kill either, since
// that path also runs runPostApprovalStep. This test builds nothing
// tagged: it runs entirely against this file's own default `finalize`
// no-op (finalize.go), so if the announcement were still made
// unconditionally from engine.go (the bug this guards against), it would
// show up here even though no finalize_v1/finalize_v2 code is compiled
// at all.
func TestEngine_DefaultBuild_OnlyAnnouncesPublicKillPoints(t *testing.T) {
	publicKillPoints := map[string]bool{
		"K1": true, "K2": true, "K3": true, "K4": true,
		"K5": true, "K6": true, "K7": true,
	}

	env := testEnv(t)
	var announced []string
	env.Announce = func(kp harness.KillPoint) error {
		announced = append(announced, string(kp))
		return nil
	}

	run := harness.RunSpec{RunID: "run-public-only", Step: "K6", AttemptID: "attempt-public-only"}
	e := &engine{}

	if err := e.Start(context.Background(), env, run); err != nil {
		t.Fatalf("Start: %v", err)
	}
	decision := harness.ApprovalDecision{Gate: "g1", Attempt: run.AttemptID, Approver: "alice", Approved: true}
	if err := e.Approve(context.Background(), env, decision); err != nil {
		t.Fatalf("Approve: %v", err)
	}

	// Reproduce the K6-kill window directly (the default build's Approve
	// finishes synchronously, so this state can't otherwise be reached
	// without a real subprocess kill -- see
	// TestEngine_Resume_NeverMovesApprovedOrCompletedBackward) and resume
	// from it, since that is the one path that reaches
	// runPostApprovalStep a second time.
	db, err := openDB(env.Home)
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	if err := withImmediateTx(db, func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE attempts SET status = 'approved', finalize_ran = 0 WHERE attempt_id = ?`, run.AttemptID)
		return err
	}); err != nil {
		t.Fatalf("seeding status: %v", err)
	}
	_ = db.Close()

	if err := e.Resume(context.Background(), env, run); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	for _, kp := range announced {
		if !publicKillPoints[kp] {
			t.Errorf("default build announced %q, which is not one of the harness's public K1-K7 kill points (announced: %v)", kp, announced)
		}
	}
}
