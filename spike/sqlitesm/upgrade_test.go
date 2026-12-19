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

// runUpgradeChildKilledAtK5 starts binary, acks every announcement except
// K5, and sends it a real SIGKILL -- not a race, a rendezvous -- the
// instant it announces K5, while it is still blocked there.
func runUpgradeChildKilledAtK5(t *testing.T, binary string, f childFlags) {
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
		if ev.KillPoint == "K5" {
			if err := ap.Kill(); err != nil {
				t.Fatalf("sending SIGKILL at K5 (action %s): %v", f.action, err)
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
		t.Fatalf("child (action %s) exited before ever announcing K5", f.action)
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

// buildTaggedRecoveryBinary builds spike/cmd/recovery with
// -tags=sqlitesm_finalize and stepLabel overridden to label at link time
// -- a real, separately compiled binary, mirroring design.md's "v1" and
// "v2-same-feature" builds.
func buildTaggedRecoveryBinary(t *testing.T, label string) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "recovery")
	cmd := exec.Command("go", "build", //nolint:gosec // fixed flags; label is a test-controlled string, never external input
		"-tags=sqlitesm_finalize",
		"-ldflags=-X github.com/onrise-factory/runtime/spike/sqlitesm.stepLabel="+label,
		"-o", bin,
		"github.com/onrise-factory/runtime/spike/cmd/recovery",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build (stepLabel=%s): %v: %s", label, err, out)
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

func queryFinalizedBy(t *testing.T, home, attemptID string) string {
	t.Helper()
	db, err := openDB(home)
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	defer func() { _ = db.Close() }()
	var finalizedBy string
	if err := db.QueryRow(`SELECT finalized_by FROM attempts WHERE attempt_id = ?`, attemptID).Scan(&finalizedBy); err != nil {
		t.Fatalf("querying finalized_by: %v", err)
	}
	return finalizedBy
}

// TestEngine_Upgrade_ChangedStepBody_FinalizeRunsUnderV2 is AC2(a): kill
// at K5 under "v1" (has the real finalize step, stepLabel=v1), rebuild
// with a changed step body under "v2-same-feature" (same finalize
// feature, stepLabel=v2), restart, approve -- the finalize step must run
// exactly once, and it must be v2's compiled code that ran it, never v1's
// (which was killed before Approve was ever called).
func TestEngine_Upgrade_ChangedStepBody_FinalizeRunsUnderV2(t *testing.T) {
	v1 := buildTaggedRecoveryBinary(t, "v1")
	v2 := buildTaggedRecoveryBinary(t, "v2")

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
	runUpgradeChildKilledAtK5(t, v1, startF)

	resumeF := f
	resumeF.action = "resume"
	runUpgradeChildToCompletion(t, v2, resumeF)

	approveF := f
	approveF.action = "approve"
	approveF.gate, approveF.approver, approveF.approved = "g1", "alice", true
	runUpgradeChildToCompletion(t, v2, approveF)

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
	if !strings.Contains(finBody, `stepLabel="v2"`) {
		t.Errorf("finalize comment body = %q, want it to state stepLabel=\"v2\"", finBody)
	}

	if got := queryFinalizedBy(t, home, f.attemptID); got != "v2" {
		t.Errorf("finalized_by = %q, want %q (v2-same-feature's compiled finalize code ran, never v1's)", got, "v2")
	}
}

// TestEngine_Upgrade_RemovedStep_RecordsDefinedOutcome is AC2(b): the
// same kill-at-K5/rebuild/restart/approve sequence, but the rebuild
// ("v2-removed") lacks finalize_fixture.go entirely (the plain default
// build), so its Approve call's finalize is the no-op in finalize.go --
// a defined, non-crashing, recorded absence of the removed step, not
// necessarily a successful finalize.
func TestEngine_Upgrade_RemovedStep_RecordsDefinedOutcome(t *testing.T) {
	v1 := buildTaggedRecoveryBinary(t, "v1")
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
	runUpgradeChildKilledAtK5(t, v1, startF)

	resumeF := f
	resumeF.action = "resume"
	runUpgradeChildToCompletion(t, v2Removed, resumeF) // must not crash

	approveF := f
	approveF.action = "approve"
	approveF.gate, approveF.approver, approveF.approved = "g1", "alice", true
	runUpgradeChildToCompletion(t, v2Removed, approveF) // must not crash

	if got := queryFinalizedBy(t, home, f.attemptID); got != "" {
		t.Errorf("finalized_by = %q, want empty (finalize never ran under either build)", got)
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
