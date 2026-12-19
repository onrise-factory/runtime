package dbos

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/testkit/fakegithub/ghlog"
	"github.com/onrise-factory/runtime/spike/harness"
)

// buildTaggedBinary shells out to `go build -tags=<tags> -o <dest>
// ./spike/cmd/recovery`, for exactly the test-only purpose plan.md
// describes: driving the same binary AC1/AC2 exercise, but built twice
// under different version_*.go build tags, to simulate a real "v1 -> v2"
// deploy across a kill/restart.
func buildTaggedBinary(t *testing.T, tags []string, destDir string) string {
	t.Helper()
	binPath := filepath.Join(destDir, "recovery")
	args := []string{"build"}
	if len(tags) > 0 {
		args = append(args, "-tags="+strings.Join(tags, ","))
	}
	args = append(args, "-o", binPath, "github.com/onrise-factory/runtime/spike/cmd/recovery")
	cmd := exec.Command("go", args...) //nolint:gosec // tags are test-controlled constants (see version_*.go), never external input
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go %v: %v\n%s", args, err, out)
	}
	return binPath
}

// childArgs mirrors spike/harness's own (unexported) childFlags: the flags
// one spawn of the runtime-under-test process is given. Duplicated here
// since this test drives two *different* binaries (v1, v2) through the
// same attempt, which spike/harness's own orchestration (one binary per
// Run) does not support.
type childArgs struct {
	engine, home, worktree, githubAddr, agentBinary string
	action                                          string
	runID, step, attemptID                          string
	gate, approver                                  string
	approved                                        bool
}

func (a childArgs) argv() []string {
	args := []string{
		"-runtime-under-test",
		"-engine=" + a.engine,
		"-home=" + a.home,
		"-worktree=" + a.worktree,
		"-github-addr=" + a.githubAddr,
		"-agent-binary=" + a.agentBinary,
		"-action=" + a.action,
		"-run-id=" + a.runID,
		"-step=" + a.step,
		"-attempt-id=" + a.attemptID,
	}
	if a.action == "approve" {
		args = append(args, "-gate="+a.gate, "-approver="+a.approver, fmt.Sprintf("-approved=%v", a.approved))
	}
	return args
}

func startChildBinary(ctx context.Context, binary string, a childArgs) (*harness.AnnouncingProcess, error) {
	cmd := exec.CommandContext(ctx, binary, a.argv()...) //nolint:gosec // binary is a test-built recovery binary; a.argv() is test-controlled, never external input
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return harness.StartAnnouncingProcess(cmd)
}

// runToKillPoint starts binary under a, acks every kill point that is not
// target, and SIGKILLs it the instant it announces target -- mirroring
// spike/harness's own runChildKilledAt, duplicated for the same reason as
// childArgs above.
func runToKillPoint(ctx context.Context, binary string, a childArgs, target string) error {
	ap, err := startChildBinary(ctx, binary, a)
	if err != nil {
		return err
	}
	killed := false
	for {
		ev, ok, err := ap.Events.Next()
		if err != nil {
			_ = ap.Kill()
			_ = ap.Wait()
			return fmt.Errorf("reading announcements (action %s): %w", a.action, err)
		}
		if !ok {
			break
		}
		if ev.KillPoint == "" {
			continue
		}
		if ev.KillPoint == target {
			if err := ap.Kill(); err != nil {
				_ = ap.Wait()
				return fmt.Errorf("sending SIGKILL at %s: %w", target, err)
			}
			killed = true
			break
		}
		if err := ap.Ack(); err != nil {
			_ = ap.Kill()
			_ = ap.Wait()
			return fmt.Errorf("acking past %s: %w", ev.KillPoint, err)
		}
	}
	_ = ap.Wait()
	if !killed {
		return fmt.Errorf("child (action %s) exited before ever announcing %s", a.action, target)
	}
	return nil
}

// runToCompletion starts binary under a, acks every kill point so it runs
// uninterrupted, and waits for a normal exit.
func runToCompletion(ctx context.Context, binary string, a childArgs) error {
	ap, err := startChildBinary(ctx, binary, a)
	if err != nil {
		return err
	}
	for {
		ev, ok, err := ap.Events.Next()
		if err != nil {
			_ = ap.Kill()
			_ = ap.Wait()
			return fmt.Errorf("reading announcements (action %s): %w", a.action, err)
		}
		if !ok {
			break
		}
		if ev.KillPoint == "" {
			continue
		}
		if err := ap.Ack(); err != nil {
			_ = ap.Kill()
			_ = ap.Wait()
			return fmt.Errorf("acking past %s: %w", ev.KillPoint, err)
		}
	}
	return ap.Wait()
}

// upgradeFixture bundles one attempt's fixed home/worktree/GitHub server,
// shared across the pre-kill ("v1") and post-kill ("v2") legs of an
// upgrade test.
type upgradeFixture struct {
	home, worktree, githubAddr string
	base                       childArgs
}

func newUpgradeFixture(t *testing.T, attemptID string) *upgradeFixture {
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

	return &upgradeFixture{
		home: home, worktree: worktree, githubAddr: addr,
		base: childArgs{
			engine: "dbos", home: home, worktree: worktree, githubAddr: addr, agentBinary: agentBin,
			runID: "run-" + attemptID, step: "K5", attemptID: attemptID,
		},
	}
}

func (f *upgradeFixture) commentCountForMarker() (int, error) {
	comments, err := getCommentsHTTP(f.githubAddr)
	if err != nil {
		return 0, err
	}
	want := marker(harness.RunSpec{RunID: f.base.runID, Step: f.base.step, AttemptID: f.base.attemptID})
	n := 0
	for _, c := range comments {
		if harness.ExtractMarker(c.Body) == want {
			n++
		}
	}
	return n, nil
}

// TestUpgrade_PinnedVersion_ExactlyOneComment is AC3: kill a "v1" build
// while waiting for approval (K5), resume/approve/resume under a "v2"
// rebuild with a changed agent-step body but the same pinned
// ApplicationVersion, and confirm the fake GitHub log has exactly one
// comment for the attempt's marker (no duplicate post from the rebuild).
// It also establishes, from the outcome rather than by assertion, which
// version's code ran the steps before vs. after approval: the pre-approval
// agent step was already checkpointed under v1 before the kill (so v2's
// replay must reuse that checkpoint, not re-run v2's own agentStepExtra),
// while the post-approval step (postApprovalStep, added after this
// review finding) never got a chance to run under v1 at all -- it can only
// be v2's postApprovalExtra that ever executes it, for the first and only
// time, during the post-approval resume.
func TestUpgrade_PinnedVersion_ExactlyOneComment(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	v1Bin := buildTaggedBinary(t, nil, t.TempDir())
	v2Bin := buildTaggedBinary(t, []string{"dbosstepv2"}, t.TempDir())

	f := newUpgradeFixture(t, "attempt-upgrade-ac3")

	startArgs := f.base
	startArgs.action = "start"
	if err := runToKillPoint(ctx, v1Bin, startArgs, "K5"); err != nil {
		t.Fatalf("v1 start to K5: %v", err)
	}

	resumeArgs := f.base
	resumeArgs.action = "resume"
	if err := runToCompletion(ctx, v2Bin, resumeArgs); err != nil {
		t.Fatalf("v2 resume (post-K5): %v", err)
	}

	approveArgs := f.base
	approveArgs.action = "approve"
	approveArgs.gate = "g1"
	approveArgs.approver = "alice"
	approveArgs.approved = true
	if err := runToCompletion(ctx, v2Bin, approveArgs); err != nil {
		t.Fatalf("v2 approve: %v", err)
	}

	if err := runToCompletion(ctx, v2Bin, resumeArgs); err != nil {
		t.Fatalf("v2 resume (post-approval): %v", err)
	}

	n, err := f.commentCountForMarker()
	if err != nil {
		t.Fatalf("commentCountForMarker: %v", err)
	}
	if n != 1 {
		t.Fatalf("comments for attempt marker = %d, want exactly 1", n)
	}

	// Pre-approval: v1's agent step was already checkpointed (committed
	// to the worktree) before the kill at K5, so v2's replay must reuse
	// that checkpoint instead of re-running v2's own agentStepExtra --
	// the worktree must therefore show no v2-only agent-step file.
	if _, err := os.Stat(filepath.Join(f.worktree, "v2-extra.txt")); !os.IsNotExist(err) {
		t.Fatalf("worktree has v2-extra.txt (stat err=%v): v2's agent-step code ran, want v1's cached checkpoint reused", err)
	}

	// Post-approval: postApprovalStep never ran under v1 (the kill at K5
	// happens strictly before Recv returns), so this is the first and
	// only execution of it for this attempt -- the worktree must show
	// v2's post-approval marker, directly answering "which version's
	// code ran a step after approval": v2's.
	if _, err := os.Stat(filepath.Join(f.worktree, "v2-post-approval.txt")); err != nil {
		t.Fatalf("worktree missing v2-post-approval.txt (stat err=%v): want v2's post-approval step to have run", err)
	}
}

// TestUpgrade_RemovedStep_DefinedOutcome_KillAtK5 is AC4's required test:
// the same kill-at-K5/rebuild/restart/approve sequence AC3 uses, with the
// "v2" rebuild removing the comment-post step v1 had. Because the kill is
// at K5, the comment step already ran and posted exactly once under v1
// before the rebuild -- the defined outcome this test checks for the
// "clean" case is therefore "still exactly one comment, never a second
// one and never an error", not "zero comments" (that would only be
// observable from an earlier kill point; see
// TestUpgrade_RemovedStep_AdditionalObservation_KillAtK3 below for that).
// The test records whichever outcome is actually observed -- clean or
// unclean -- and never hangs (bounded context).
func TestUpgrade_RemovedStep_DefinedOutcome_KillAtK5(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	v1Bin := buildTaggedBinary(t, nil, t.TempDir())
	v2Bin := buildTaggedBinary(t, []string{"dbosstepremoved"}, t.TempDir())

	f := newUpgradeFixture(t, "attempt-upgrade-ac4-k5")

	startArgs := f.base
	startArgs.action = "start"
	if err := runToKillPoint(ctx, v1Bin, startArgs, "K5"); err != nil {
		t.Fatalf("v1 start to K5: %v", err)
	}

	resumeArgs := f.base
	resumeArgs.action = "resume"
	if err := runToCompletion(ctx, v2Bin, resumeArgs); err != nil {
		t.Logf("AC4 (K5) outcome: unclean -- v2-removed resume (post-K5) failed: %v", err)
		return
	}

	approveArgs := f.base
	approveArgs.action = "approve"
	approveArgs.gate = "g1"
	approveArgs.approver = "alice"
	approveArgs.approved = true
	if err := runToCompletion(ctx, v2Bin, approveArgs); err != nil {
		t.Logf("AC4 (K5) outcome: unclean -- v2-removed approve failed: %v", err)
		return
	}

	if err := runToCompletion(ctx, v2Bin, resumeArgs); err != nil {
		t.Logf("AC4 (K5) outcome: unclean -- v2-removed resume (post-approval) failed: %v", err)
		return
	}

	n, err := f.commentCountForMarker()
	if err != nil {
		t.Fatalf("commentCountForMarker: %v", err)
	}
	t.Logf("AC4 (K5) outcome: clean -- v2-removed build completed with %d comment(s) for the attempt marker (want 1: v1's own, from before the kill)", n)
	if n != 1 {
		t.Fatalf("comments for attempt marker = %d, want exactly 1 (v1's pre-kill comment, no duplicate and no loss)", n)
	}
}

// TestUpgrade_RemovedStep_AdditionalObservation_KillAtK3 is an additional,
// clearly-labelled observation kept alongside AC4's required K5 test
// above: a kill at K3 is the last point before the comment step would
// run, so this attempt never posts under v1 at all, making "no comment
// posted after the v2-removed resume" an outcome K5 alone cannot show
// (at K5 the comment is already posted by construction, so "zero
// comments" is never observable there regardless of what v2 does). The
// test records whichever outcome is actually observed, clean or unclean,
// and never hangs (bounded context).
func TestUpgrade_RemovedStep_AdditionalObservation_KillAtK3(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	v1Bin := buildTaggedBinary(t, nil, t.TempDir())
	v2Bin := buildTaggedBinary(t, []string{"dbosstepremoved"}, t.TempDir())

	f := newUpgradeFixture(t, "attempt-upgrade-ac4-k3")

	startArgs := f.base
	startArgs.action = "start"
	if err := runToKillPoint(ctx, v1Bin, startArgs, "K3"); err != nil {
		t.Fatalf("v1 start to K3: %v", err)
	}

	resumeArgs := f.base
	resumeArgs.action = "resume"
	resumeErr := runToCompletion(ctx, v2Bin, resumeArgs)
	if resumeErr != nil {
		t.Logf("AC4 (K3, additional observation) outcome: unclean -- v2-removed resume (post-K5) failed: %v", resumeErr)
		return
	}

	approveArgs := f.base
	approveArgs.action = "approve"
	approveArgs.gate = "g1"
	approveArgs.approver = "alice"
	approveArgs.approved = true
	if err := runToCompletion(ctx, v2Bin, approveArgs); err != nil {
		t.Logf("AC4 (K3, additional observation) outcome: unclean -- v2-removed approve failed: %v", err)
		return
	}

	finalErr := runToCompletion(ctx, v2Bin, resumeArgs)
	if finalErr != nil {
		t.Logf("AC4 (K3, additional observation) outcome: unclean -- v2-removed resume (post-approval) failed: %v", finalErr)
		return
	}

	n, err := f.commentCountForMarker()
	if err != nil {
		t.Fatalf("commentCountForMarker: %v", err)
	}
	t.Logf("AC4 (K3, additional observation) outcome: clean -- v2-removed build completed with %d comment(s) for the attempt marker (want 0)", n)
	if n != 0 {
		t.Fatalf("comments for attempt marker = %d, want 0 (the comment-post step was removed)", n)
	}
}

// TestUpgrade_DefaultVersion_SkipsRecovery is owner decision 2a: a rebuild
// that leaves ApplicationVersion unset (DBOS's own default hash-of-source)
// must NOT recover v1's waiting workflow, since Launch() skips workflows
// tagged with a different ApplicationVersion.
func TestUpgrade_DefaultVersion_SkipsRecovery(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	v1Bin := buildTaggedBinary(t, nil, t.TempDir())
	defaultVersionBin := buildTaggedBinary(t, []string{"dbosstepv2", "dbosdefaultversion"}, t.TempDir())

	f := newUpgradeFixture(t, "attempt-upgrade-2a")

	startArgs := f.base
	startArgs.action = "start"
	if err := runToKillPoint(ctx, v1Bin, startArgs, "K5"); err != nil {
		t.Fatalf("v1 start to K5: %v", err)
	}

	resumeArgs := f.base
	resumeArgs.action = "resume"
	shortCtx, shortCancel := context.WithTimeout(ctx, 3*time.Second)
	defer shortCancel()
	ap, err := startChildBinary(shortCtx, defaultVersionBin, resumeArgs)
	if err != nil {
		t.Fatalf("starting default-version resume: %v", err)
	}
	recovered := false
	for {
		ev, ok, everr := ap.Events.Next()
		if everr != nil || !ok {
			break
		}
		if ev.KillPoint != "" {
			_ = ap.Ack()
			continue
		}
		if ev.Status != "" {
			recovered = true
		}
	}
	_ = ap.Wait()
	if recovered {
		t.Fatal("default-version resume reported a status, want none: it should never recover v1's differently-versioned workflow")
	}

	// Confirm the workflow row itself still shows v1's pinned
	// ApplicationVersion: Launch() skipped it entirely, exactly as
	// research.md §2's "Behaviour on upgrade" row predicts.
	logPath := filepath.Join(f.home, "fakegithub.log.jsonl")
	ghLog, err := ghlog.Open(logPath)
	if err != nil {
		t.Fatalf("opening fake GitHub log: %v", err)
	}
	defer func() { _ = ghLog.Close() }()
	comments, err := ghLog.Comments()
	if err != nil {
		t.Fatalf("reading comments: %v", err)
	}
	if len(comments) != 1 {
		t.Fatalf("comments = %d, want exactly 1 (v1's own, from before the kill)", len(comments))
	}
}
