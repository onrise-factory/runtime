package sqlitesm

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/onrise-factory/runtime/internal/testkit/fakegithub/ghlog"
	"github.com/onrise-factory/runtime/spike/harness"
)

// childFlags reproduces, at this package's level, the shape
// spike/harness/run.go's own unexported childFlags.args() builds -- that
// helper is private to package harness, so design.md's "Upgrade tests"
// section has this test reproduce it directly rather than exporting it.
type childFlags struct {
	engine, home, worktree, githubAddr, agentBinary string
	action                                          string
	runID, step, attemptID                          string
	gate, approver                                  string
	approved                                        bool
}

func (f childFlags) args() []string {
	args := []string{
		"-runtime-under-test",
		"-engine=" + f.engine,
		"-home=" + f.home,
		"-worktree=" + f.worktree,
		"-github-addr=" + f.githubAddr,
		"-agent-binary=" + f.agentBinary,
		"-action=" + f.action,
		"-run-id=" + f.runID,
		"-step=" + f.step,
		"-attempt-id=" + f.attemptID,
	}
	if f.action == "approve" {
		args = append(args, "-gate="+f.gate, "-approver="+f.approver, fmt.Sprintf("-approved=%v", f.approved))
	}
	return args
}

func startUpgradeChild(t *testing.T, binary string, f childFlags) *harness.AnnouncingProcess {
	t.Helper()
	cmd := exec.Command(binary, f.args()...) //nolint:gosec // binary is a test-built recovery binary; args are test-controlled
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	ap, err := harness.StartAnnouncingProcess(cmd)
	if err != nil {
		t.Fatalf("starting %s (action %s): %v", binary, f.action, err)
	}
	return ap
}

// runUpgradeChildKilledAt starts binary, acks every announcement except
// target, and sends it a real SIGKILL -- not a race, a rendezvous -- the
// instant it announces target, while it is still blocked there.
func runUpgradeChildKilledAt(t *testing.T, binary string, f childFlags, target string) {
	t.Helper()
	ap := startUpgradeChild(t, binary, f)
	killed := false
	for {
		ev, ok, err := ap.Events.Next()
		if err != nil {
			t.Fatalf("reading announcements (action %s): %v", f.action, err)
		}
		if !ok {
			break
		}
		if ev.KillPoint == "" {
			continue
		}
		if ev.KillPoint == target {
			if err := ap.Kill(); err != nil {
				t.Fatalf("sending SIGKILL at %s (action %s): %v", target, f.action, err)
			}
			killed = true
			break
		}
		if err := ap.Ack(); err != nil {
			t.Fatalf("acking past %s (action %s): %v", ev.KillPoint, f.action, err)
		}
	}
	_ = ap.Wait() // the kill makes this an expected non-nil error; nothing to assert on.
	if !killed {
		t.Fatalf("child (action %s) exited before ever announcing %s", f.action, target)
	}
}

// runUpgradeChildToCompletion starts binary, acks every announcement so
// it runs uninterrupted, and requires a normal exit.
func runUpgradeChildToCompletion(t *testing.T, binary string, f childFlags) {
	t.Helper()
	ap := startUpgradeChild(t, binary, f)
	for {
		ev, ok, err := ap.Events.Next()
		if err != nil {
			t.Fatalf("reading announcements (action %s): %v", f.action, err)
		}
		if !ok {
			break
		}
		if ev.KillPoint == "" {
			continue
		}
		if err := ap.Ack(); err != nil {
			t.Fatalf("acking past %s (action %s): %v", ev.KillPoint, f.action, err)
		}
	}
	if err := ap.Wait(); err != nil {
		t.Fatalf("child (action %s) failed: %v", f.action, err)
	}
}

// buildRecoveryBinaryWithTag builds spike/cmd/recovery with -tags=tag --
// a real, separately compiled binary. Used with "sqlitesm_finalize_v1"
// and "sqlitesm_finalize_v2", each selecting a genuinely different
// finalize function body (finalize_v1.go / finalize_v2.go), not the same
// code with a linker-set string swapped.
func buildRecoveryBinaryWithTag(t *testing.T, tag string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "recovery")
	cmd := exec.Command("go", "build", //nolint:gosec // fixed flags; tag is a test-controlled string, never external input
		"-tags="+tag,
		"-o", bin,
		"github.com/onrise-factory/runtime/spike/cmd/recovery",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build (tags=%s): %v: %s", tag, err, out)
	}
	return bin
}

func countMarkers(comments []ghlog.CommentRecord, want string) (count int, lastBody string) {
	for _, c := range comments {
		if harness.ExtractMarker(c.Body) == want {
			count++
			lastBody = c.Body
		}
	}
	return count, lastBody
}

// attemptState is attempts' own post-approval bookkeeping: status (the
// terminal value is "completed"), whether the post-approval step ran at
// all (finalizeRan, regardless of whether it did real work), and which
// build's code ran it, if any (finalizedBy, "" for the no-op).
type attemptState struct {
	status      string
	finalizeRan int
	finalizedBy string
}

func queryAttemptState(t *testing.T, home, attemptID string) attemptState {
	t.Helper()
	db, err := openDB(home)
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer func() { _ = db.Close() }()
	var s attemptState
	if err := db.QueryRow(`SELECT status, finalize_ran, finalized_by FROM attempts WHERE attempt_id = ?`, attemptID).
		Scan(&s.status, &s.finalizeRan, &s.finalizedBy); err != nil {
		t.Fatalf("querying attempt state: %v", err)
	}
	return s
}

// TestEngine_Upgrade_ChangedStepBody_FinalizeRunsUnderV2 is AC2(a): kill
// at K5 under "v1" (finalize_v1.go: a fixed, content-independent
// comment), rebuild with a genuinely different step body under "v2"
// (finalize_v2.go: reads the worktree's edited file and embeds its real
// byte size), restart, approve -- the finalize step must run exactly
// once, and it must be v2's compiled code that ran it, never v1's (which
// was killed before Approve was ever called). The assertion on the
// embedded byte count is itself the proof: v1's code never reads the
// file at all, so that value can only appear if v2's body actually ran.
func TestEngine_Upgrade_ChangedStepBody_FinalizeRunsUnderV2(t *testing.T) {
	v1 := buildRecoveryBinaryWithTag(t, "sqlitesm_finalize_v1")
	v2 := buildRecoveryBinaryWithTag(t, "sqlitesm_finalize_v2")

	home := t.TempDir()
	worktree := filepath.Join(home, "worktree")
	if err := os.MkdirAll(worktree, 0o750); err != nil {
		t.Fatalf("mkdir worktree: %v", err)
	}
	githubAddr, logPath := startFakeGitHubWithLog(t)

	f := childFlags{
		engine: "sqlitesm", home: home, worktree: worktree,
		githubAddr: githubAddr, agentBinary: testAgentBinary,
		runID: "run-up-a", step: "K5", attemptID: "attempt-up-a",
	}

	startF := f
	startF.action = "start"
	runUpgradeChildKilledAt(t, v1, startF, "K5")

	resumeF := f
	resumeF.action = "resume"
	runUpgradeChildToCompletion(t, v2, resumeF)

	approveF := f
	approveF.action = "approve"
	approveF.gate, approveF.approver, approveF.approved = "g1", "alice", true
	runUpgradeChildToCompletion(t, v2, approveF)

	wantSize, err := editedFileSizeForTest(worktree)
	if err != nil {
		t.Fatalf("stat edited file: %v", err)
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

	originalMarker := f.runID + "/" + f.step + "/" + f.attemptID
	finMarker := "fin:" + originalMarker

	originalCount, _ := countMarkers(comments, originalMarker)
	if originalCount != 1 {
		t.Errorf("original-marker comments = %d, want 1 (no duplicate result comment)", originalCount)
	}
	finCount, finBody := countMarkers(comments, finMarker)
	if finCount != 1 {
		t.Errorf("fin-marker comments = %d, want 1 (finalize ran exactly once)", finCount)
	}
	wantBody := fmt.Sprintf("finalize v2: edited file is %d bytes", wantSize)
	if !strings.Contains(finBody, wantBody) {
		t.Errorf("finalize comment body = %q, want it to contain %q (only v2's body reads the file to compute this)", finBody, wantBody)
	}

	state := queryAttemptState(t, home, f.attemptID)
	if state.finalizedBy != "v2" {
		t.Errorf("finalized_by = %q, want %q (v2's compiled finalize code ran, never v1's)", state.finalizedBy, "v2")
	}
	if state.finalizeRan != 1 {
		t.Errorf("finalize_ran = %d, want 1", state.finalizeRan)
	}
	if state.status != "completed" {
		t.Errorf("status = %q, want %q", state.status, "completed")
	}
}

// editedFileSizeForTest mirrors finalize_v2.go's own editedFileSize (not
// importable here: that file is build-tag-gated, and this test runs
// untagged), so the test can independently compute the same value
// finalize_v2's comment body embeds.
func editedFileSizeForTest(worktree string) (int64, error) {
	info, err := os.Stat(filepath.Join(worktree, "agent-edit.txt"))
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

// TestEngine_Upgrade_RemovedStep_RecordsDefinedOutcome is AC2(b): the
// same kill-at-K5/rebuild/restart/approve sequence, but the rebuild
// ("v2-removed") lacks either finalize_v1.go or finalize_v2.go entirely
// (the plain default build), so its Approve call's finalize is the no-op
// in finalize.go. The outcome must still be explicit and distinguishable
// from "the post-approval step hasn't run yet": status reaches the
// terminal "completed" and finalize_ran=1 either way (runPostApprovalStep
// records that the step ran, even when what ran did nothing), while
// finalized_by stays "" and no fin:-marked comment is posted -- a defined,
// non-crashing, recorded absence of the removed step, not a successful
// finalize and not silent ambiguity with "not run yet" (which would be
// status="approved", finalize_ran=0).
func TestEngine_Upgrade_RemovedStep_RecordsDefinedOutcome(t *testing.T) {
	v1 := buildRecoveryBinaryWithTag(t, "sqlitesm_finalize_v1")
	v2Removed, err := harness.BuildBinary("github.com/onrise-factory/runtime/spike/cmd/recovery", t.TempDir())
	if err != nil {
		t.Fatalf("building v2-removed: %v", err)
	}

	home := t.TempDir()
	worktree := filepath.Join(home, "worktree")
	if err := os.MkdirAll(worktree, 0o750); err != nil {
		t.Fatalf("mkdir worktree: %v", err)
	}
	githubAddr, logPath := startFakeGitHubWithLog(t)

	f := childFlags{
		engine: "sqlitesm", home: home, worktree: worktree,
		githubAddr: githubAddr, agentBinary: testAgentBinary,
		runID: "run-up-b", step: "K5", attemptID: "attempt-up-b",
	}

	startF := f
	startF.action = "start"
	runUpgradeChildKilledAt(t, v1, startF, "K5")

	resumeF := f
	resumeF.action = "resume"
	runUpgradeChildToCompletion(t, v2Removed, resumeF) // must not crash

	approveF := f
	approveF.action = "approve"
	approveF.gate, approveF.approver, approveF.approved = "g1", "alice", true
	runUpgradeChildToCompletion(t, v2Removed, approveF) // must not crash

	state := queryAttemptState(t, home, f.attemptID)
	if state.finalizedBy != "" {
		t.Errorf("finalized_by = %q, want empty (finalize never ran under either build)", state.finalizedBy)
	}
	if state.finalizeRan != 1 {
		t.Errorf("finalize_ran = %d, want 1 (the post-approval step ran -- as a no-op -- not left ambiguous with \"not run yet\")", state.finalizeRan)
	}
	if state.status != "completed" {
		t.Errorf("status = %q, want %q (an explicit terminal outcome, recording the removed step's absence)", state.status, "completed")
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

	originalMarker := f.runID + "/" + f.step + "/" + f.attemptID
	finMarker := "fin:" + originalMarker

	originalCount, _ := countMarkers(comments, originalMarker)
	if originalCount != 1 {
		t.Errorf("original-marker comments = %d, want 1 (unchanged from before the kill)", originalCount)
	}
	finCount, _ := countMarkers(comments, finMarker)
	if finCount != 0 {
		t.Errorf("fin-marker comments = %d, want 0 (the removed step never ran)", finCount)
	}
}

// TestEngine_Approve_KilledAtK6_ResumeCompletesPostApprovalStepOnce is
// the regression test for issue 1: the harness contract (spike/harness's
// Engine.Approve doc) defines K6 as after the decision is stored and
// before the run resumes -- so a real SIGKILL at K6 must land after the
// decision is durably persisted and counted, but strictly before the
// post-approval step (finalize) has run. A later Resume must complete
// that step exactly once: no duplicate finalize comment, and
// finalized_by/finalize_ran/status must end up exactly as an
// uninterrupted Approve would have left them.
func TestEngine_Approve_KilledAtK6_ResumeCompletesPostApprovalStepOnce(t *testing.T) {
	bin := buildRecoveryBinaryWithTag(t, "sqlitesm_finalize_v1")

	home := t.TempDir()
	worktree := filepath.Join(home, "worktree")
	if err := os.MkdirAll(worktree, 0o750); err != nil {
		t.Fatalf("mkdir worktree: %v", err)
	}
	githubAddr, logPath := startFakeGitHubWithLog(t)

	f := childFlags{
		engine: "sqlitesm", home: home, worktree: worktree,
		githubAddr: githubAddr, agentBinary: testAgentBinary,
		runID: "run-k6", step: "K6", attemptID: "attempt-k6",
	}

	startF := f
	startF.action = "start"
	runUpgradeChildToCompletion(t, bin, startF) // reaches waiting_approval

	approveF := f
	approveF.action = "approve"
	approveF.gate, approveF.approver, approveF.approved = "g1", "alice", true
	runUpgradeChildKilledAt(t, bin, approveF, "K6")

	// Before resuming: the decision must already be durably stored and
	// counted (that's what K6 being announced at all means), but the
	// post-approval step must not have run yet -- otherwise this test
	// is not exercising the K6 window issue 1 is about.
	preResume := queryAttemptState(t, home, f.attemptID)
	if preResume.finalizeRan != 0 {
		t.Fatalf("finalize_ran = %d before Resume, want 0 (the kill at K6 should land before the post-approval step runs)", preResume.finalizeRan)
	}
	counted, err := harness.ApprovalCounted(home, "g1", f.attemptID, "alice")
	if err != nil {
		t.Fatalf("ApprovalCounted: %v", err)
	}
	if !counted {
		t.Fatalf("ApprovalCounted = false before Resume, want true (the decision must be stored and counted before K6 is announced)")
	}

	resumeF := f
	resumeF.action = "resume"
	runUpgradeChildToCompletion(t, bin, resumeF)

	state := queryAttemptState(t, home, f.attemptID)
	if state.finalizeRan != 1 {
		t.Errorf("finalize_ran = %d after Resume, want 1", state.finalizeRan)
	}
	if state.finalizedBy != "v1" {
		t.Errorf("finalized_by = %q after Resume, want %q", state.finalizedBy, "v1")
	}
	if state.status != "completed" {
		t.Errorf("status = %q after Resume, want %q", state.status, "completed")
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
	finMarker := "fin:" + f.runID + "/" + f.step + "/" + f.attemptID
	finCount, _ := countMarkers(comments, finMarker)
	if finCount != 1 {
		t.Errorf("fin-marker comments = %d, want exactly 1 (no duplicate finalize comment across the kill+resume)", finCount)
	}
}

// TestEngine_PostApprovalFinalizeComment_KilledBeforeCommit_ResumeDoesNotDuplicate
// is the regression test for review-fix round 2's issue 2: finalize
// posts its comment (and records finalized_by) before runPostApprovalStep
// commits finalize_ran, so a real crash in that window left finalize_ran
// at 0; a later Resume would then re-run finalize and post a second
// comment (violating I1). Uses the fixed string
// "X-test-post-approval-comment-posted" -- the test-only announcement
// finalize_v1.go/finalize_v2.go each define as
// testKillPointPostApprovalCommentPosted (not one of the harness's
// public K1-K7 points, and not usable by name from this file: it's
// defined only in those build-tagged files, which this untagged test
// file can't import) -- to land a real SIGKILL exactly there.
func TestEngine_PostApprovalFinalizeComment_KilledBeforeCommit_ResumeDoesNotDuplicate(t *testing.T) {
	bin := buildRecoveryBinaryWithTag(t, "sqlitesm_finalize_v1")

	home := t.TempDir()
	worktree := filepath.Join(home, "worktree")
	if err := os.MkdirAll(worktree, 0o750); err != nil {
		t.Fatalf("mkdir worktree: %v", err)
	}
	githubAddr, logPath := startFakeGitHubWithLog(t)

	f := childFlags{
		engine: "sqlitesm", home: home, worktree: worktree,
		githubAddr: githubAddr, agentBinary: testAgentBinary,
		runID: "run-fin-crash", step: "K6", attemptID: "attempt-fin-crash",
	}

	startF := f
	startF.action = "start"
	runUpgradeChildToCompletion(t, bin, startF)

	approveF := f
	approveF.action = "approve"
	approveF.gate, approveF.approver, approveF.approved = "g1", "alice", true
	runUpgradeChildKilledAt(t, bin, approveF, "X-test-post-approval-comment-posted")

	// Before resuming: finalize's own write (the comment and
	// finalized_by) must already be durably done, but finalize_ran must
	// not yet be committed -- otherwise this isn't exercising the crash
	// window issue 2 is about.
	pre := queryAttemptState(t, home, f.attemptID)
	if pre.finalizedBy != "v1" {
		t.Fatalf("finalized_by = %q before Resume, want %q (finalize's own write must land before the kill)", pre.finalizedBy, "v1")
	}
	if pre.finalizeRan != 0 {
		t.Fatalf("finalize_ran = %d before Resume, want 0 (the kill should land before it is committed)", pre.finalizeRan)
	}

	resumeF := f
	resumeF.action = "resume"
	runUpgradeChildToCompletion(t, bin, resumeF)

	post := queryAttemptState(t, home, f.attemptID)
	if post.finalizeRan != 1 {
		t.Errorf("finalize_ran = %d after Resume, want 1", post.finalizeRan)
	}
	if post.status != "completed" {
		t.Errorf("status = %q after Resume, want %q", post.status, "completed")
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
	finMarker := "fin:" + f.runID + "/" + f.step + "/" + f.attemptID
	finCount, _ := countMarkers(comments, finMarker)
	if finCount != 1 {
		t.Errorf("fin-marker comments = %d, want exactly 1 (no duplicate finalize comment across the crash+resume)", finCount)
	}
}
