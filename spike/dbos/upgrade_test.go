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

	tdbos "github.com/dbos-inc/dbos-transact-golang/dbos"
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
	// only execution of it for this attempt -- env.Home must show v2's
	// post-approval marker, directly answering "which version's code ran
	// a step after approval": v2's. The marker lives under home, not the
	// worktree (review fix, round 2: a worktree write here was never
	// committed, so it would leave the worktree dirty relative to its
	// recorded commit -- see the regression check right below).
	if _, err := os.Stat(filepath.Join(f.home, "v2-post-approval.txt")); err != nil {
		t.Fatalf("home missing v2-post-approval.txt (stat err=%v): want v2's post-approval step to have run", err)
	}

	// Regression check (review, round 2): Resume's rule 3 promises the
	// worktree sits at its recorded base/result commit before runAttempt
	// ever runs again (harness.Engine.Resume's own godoc). The
	// post-approval step must not undo that: the worktree's HEAD must
	// still equal whatever commit is recorded, and nothing in the
	// worktree may be left uncommitted.
	base, result, err := harness.LoadCommits(f.home)
	if err != nil {
		t.Fatalf("LoadCommits: %v", err)
	}
	wantCommit := base
	if result != "" {
		wantCommit = result
	}
	gotCommit, err := runGit(f.worktree, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("git rev-parse HEAD in worktree: %v", err)
	}
	if gotCommit != wantCommit {
		t.Fatalf("worktree HEAD = %s, want the recorded commit %s", gotCommit, wantCommit)
	}
	status, err := runGit(f.worktree, "status", "--porcelain")
	if err != nil {
		t.Fatalf("git status --porcelain in worktree: %v", err)
	}
	if status != "" {
		t.Fatalf("worktree is dirty after the post-approval step, want clean at the recorded commit:\n%s", status)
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

// appversionOf builds and runs spike/dbos/cmd/appversion under the given
// tags and returns the ApplicationVersion that build computes for itself
// by default (ApplicationVersion left unset): the last non-empty line of
// its stdout (earlier lines are DBOS's own slog startup noise, also
// written to stdout).
func appversionOf(t *testing.T, tags []string) string {
	t.Helper()
	bin := buildTaggedAppversionBinary(t, tags, t.TempDir())
	out, err := exec.Command(bin).Output() //nolint:gosec // bin is a binary this test just built from a fixed, test-controlled source path
	if err != nil {
		t.Fatalf("running appversion (tags=%v): %v", tags, err)
	}
	lines := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	last := lines[len(lines)-1]
	if last == "" {
		t.Fatalf("appversion (tags=%v) printed no version line; full output:\n%s", tags, out)
	}
	return last
}

func buildTaggedAppversionBinary(t *testing.T, tags []string, destDir string) string {
	t.Helper()
	binPath := filepath.Join(destDir, "appversion")
	args := []string{"build"}
	if len(tags) > 0 {
		args = append(args, "-tags="+strings.Join(tags, ","))
	}
	args = append(args, "-o", binPath, "github.com/onrise-factory/runtime/spike/dbos/cmd/appversion")
	cmd := exec.Command("go", args...) //nolint:gosec // tags are test-controlled constants (see version_*.go), never external input
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go %v: %v\n%s", args, err, out)
	}
	return binPath
}

// TestUpgrade_DefaultVersion_SkipsRecovery is owner decision 2a: a rebuild
// that leaves ApplicationVersion unset (DBOS's own default hash-of-source)
// must NOT recover v1's waiting workflow, since Launch() skips workflows
// tagged with a different ApplicationVersion. Review finding: both sides
// of this comparison must themselves be built with the default version
// (not one pinned, one default), and the test must show the two computed
// versions actually differ and that the stored workflow row's own version
// is the one v1 computed, not just that no status was reported within a
// timeout.
func TestUpgrade_DefaultVersion_SkipsRecovery(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// Both builds leave ApplicationVersion unset: v1DefaultBin is v1's
	// agent-step body (the untagged default) with dbosdefaultversion;
	// v2DefaultBin is v2's agent-step body with the same tag. Their
	// default versions must differ for a real reason (different compiled
	// bytes), confirmed independently below via appversionOf, not merely
	// asserted.
	v1DefaultBin := buildTaggedBinary(t, []string{"dbosdefaultversion"}, t.TempDir())
	v2DefaultBin := buildTaggedBinary(t, []string{"dbosstepv2", "dbosdefaultversion"}, t.TempDir())

	v1Version := appversionOf(t, []string{"dbosdefaultversion"})
	v2Version := appversionOf(t, []string{"dbosstepv2", "dbosdefaultversion"})
	if v1Version == "" || v2Version == "" {
		t.Fatalf("appversionOf returned an empty version: v1=%q v2=%q", v1Version, v2Version)
	}
	if v1Version == v2Version {
		t.Fatalf("v1 and v2 default ApplicationVersion are identical (%q): this test needs them to genuinely differ, not merely be two separate builds", v1Version)
	}
	t.Logf("default ApplicationVersion: v1=%s v2=%s", v1Version, v2Version)

	f := newUpgradeFixture(t, "attempt-upgrade-2a")

	startArgs := f.base
	startArgs.action = "start"
	if err := runToKillPoint(ctx, v1DefaultBin, startArgs, "K5"); err != nil {
		t.Fatalf("v1 (default version) start to K5: %v", err)
	}

	// Read back the workflow row's own stored ApplicationVersion directly
	// -- this is v1DefaultBin's own computed default, independent of
	// appversionOf's separate helper binary (which only proves the two
	// *values* differ, not that this specific row holds v1's).
	client, cleanupClient, err := newClient(f.home)
	if err != nil {
		t.Fatalf("newClient: %v", err)
	}
	storedBefore, err := tdbos.RetrieveWorkflow[attemptResult](client, f.base.attemptID)
	if err != nil {
		cleanupClient()
		t.Fatalf("RetrieveWorkflow (before v2 resume): %v", err)
	}
	statusBefore, err := storedBefore.GetStatus()
	cleanupClient()
	if err != nil {
		t.Fatalf("GetStatus (before v2 resume): %v", err)
	}
	if statusBefore.ApplicationVersion == "" {
		t.Fatal("stored workflow row has an empty ApplicationVersion before the v2 resume")
	}
	if statusBefore.ApplicationVersion == v2Version {
		t.Fatalf("stored workflow row's ApplicationVersion (%s) already equals v2's computed default (%s) before v2 ever ran: the fixture is not isolating the two builds", statusBefore.ApplicationVersion, v2Version)
	}

	resumeArgs := f.base
	resumeArgs.action = "resume"
	shortCtx, shortCancel := context.WithTimeout(ctx, 3*time.Second)
	defer shortCancel()
	ap, err := startChildBinary(shortCtx, v2DefaultBin, resumeArgs)
	if err != nil {
		t.Fatalf("starting default-version (v2) resume: %v", err)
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
		t.Fatal("v2 (default version) resume reported a status, want none: it should never recover v1's differently-versioned workflow")
	}

	// The observed outcome, tied directly to the version difference
	// established above: the stored row's ApplicationVersion is
	// unchanged -- still v1's, never touched by v2's resume attempt,
	// because Launch() skipped recovering it entirely (research.md §2,
	// "Behaviour on upgrade").
	client2, cleanupClient2, err := newClient(f.home)
	if err != nil {
		t.Fatalf("newClient (after v2 resume): %v", err)
	}
	defer cleanupClient2()
	storedAfter, err := tdbos.RetrieveWorkflow[attemptResult](client2, f.base.attemptID)
	if err != nil {
		t.Fatalf("RetrieveWorkflow (after v2 resume): %v", err)
	}
	statusAfter, err := storedAfter.GetStatus()
	if err != nil {
		t.Fatalf("GetStatus (after v2 resume): %v", err)
	}
	if statusAfter.ApplicationVersion != statusBefore.ApplicationVersion {
		t.Fatalf("stored ApplicationVersion changed from %s to %s across the v2 resume attempt, want unchanged", statusBefore.ApplicationVersion, statusAfter.ApplicationVersion)
	}
	if statusAfter.ApplicationVersion == v2Version {
		t.Fatalf("stored ApplicationVersion (%s) now equals v2's computed default (%s): v2 recovered and overwrote v1's row", statusAfter.ApplicationVersion, v2Version)
	}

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
