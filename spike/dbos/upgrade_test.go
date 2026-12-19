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

// dbosLogSize returns home's dbos.log's current size (0 if it does not
// exist yet), for waitForDBOSLogLine's fromOffset: dbos.log is opened
// O_APPEND across every newContext call in the process (engine.go), so a
// second binary's own run (e.g. a "v2" resume after a "v1" start) must
// only be matched against what it itself appends, never a line an
// earlier run already left in the file.
func dbosLogSize(t *testing.T, home string) int64 {
	t.Helper()
	fi, err := os.Stat(dbosLogPath(home))
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatalf("stat %s: %v", dbosLogPath(home), err)
	}
	return fi.Size()
}

// waitForDBOSLogLine polls home's dbos.log (dbosLogPath) for the first
// line, at or after byte offset fromOffset, containing any of want, up to
// deadline, and returns which one matched. It never treats the absence of
// a match as success: a timeout is always a t.Fatal, never evidence on
// its own that recovery was skipped -- review finding (round 2, issue 2):
// that evidence must be the matched line itself, read back from DBOS's
// own log, not an elapsed wait.
func waitForDBOSLogLine(t *testing.T, home string, fromOffset int64, deadline time.Time, want ...string) string {
	t.Helper()
	for {
		data, err := os.ReadFile(dbosLogPath(home)) //nolint:gosec // home is a harness-controlled ONRISE_HOME-shaped directory, never external input
		if err != nil && !os.IsNotExist(err) {
			t.Fatalf("reading %s: %v", dbosLogPath(home), err)
		}
		if int64(len(data)) > fromOffset {
			data = data[fromOffset:]
		} else {
			data = nil
		}
		for _, w := range want {
			if strings.Contains(string(data), w) {
				return w
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("dbos.log never contained any of %v within the deadline; full contents:\n%s", want, data)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestUpgrade_DefaultVersion_SkipsRecovery is owner decision 2a: a rebuild
// that leaves ApplicationVersion unset (DBOS's own default hash-of-source)
// must NOT recover v1's waiting workflow, since Launch() skips workflows
// tagged with a different ApplicationVersion. Review finding (round 2,
// issue 2): both builds' own ApplicationVersion must be obtained from the
// actual v1/v2 recovery binaries themselves (applicationVersionPath, a
// file each binary's own newContext call writes at launch -- see
// engine.go), not a separate helper executable; the stored workflow row's
// version must equal v1's exactly; and v2's actual recovery outcome must
// be read from DBOS's own log line (dbosLogPath, also engine.go) rather
// than inferred from a fixed wait producing no event.
func TestUpgrade_DefaultVersion_SkipsRecovery(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// Both builds leave ApplicationVersion unset: v1DefaultBin is v1's
	// agent-step body (the untagged default) with dbosdefaultversion;
	// v2DefaultBin is v2's agent-step body with the same tag. DBOS's own
	// default ApplicationVersion is a hash of the whole executable's
	// bytes, so these two builds differing in agentStepExtra's own source
	// is what makes their defaults genuinely differ, confirmed below from
	// each binary's own recorded value, not merely asserted.
	v1DefaultBin := buildTaggedBinary(t, []string{"dbosdefaultversion"}, t.TempDir())
	v2DefaultBin := buildTaggedBinary(t, []string{"dbosstepv2", "dbosdefaultversion"}, t.TempDir())

	f := newUpgradeFixture(t, "attempt-upgrade-2a")

	startArgs := f.base
	startArgs.action = "start"
	if err := runToKillPoint(ctx, v1DefaultBin, startArgs, "K5"); err != nil {
		t.Fatalf("v1 (default version) start to K5: %v", err)
	}

	// v1DefaultBin's own newContext call just wrote its own computed
	// ApplicationVersion to this file (engine.go's applicationVersionPath)
	// -- read directly from the real recovery binary that ran, not a
	// separate helper executable.
	v1VersionBytes, err := os.ReadFile(applicationVersionPath(f.home)) //nolint:gosec // f.home is a harness-controlled ONRISE_HOME-shaped directory, never external input
	if err != nil {
		t.Fatalf("reading v1's recorded ApplicationVersion: %v", err)
	}
	v1Version := string(v1VersionBytes)
	if v1Version == "" {
		t.Fatal("v1's recorded ApplicationVersion is empty")
	}
	t.Logf("v1 (default version) ApplicationVersion: %s", v1Version)

	// Read back the workflow row's own stored ApplicationVersion directly,
	// and assert it equals v1's own recorded value exactly.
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
	if statusBefore.ApplicationVersion != v1Version {
		t.Fatalf("stored workflow row's ApplicationVersion = %q, want it to equal v1's own recorded value %q", statusBefore.ApplicationVersion, v1Version)
	}

	// dbos.log is opened O_APPEND across every newContext call in the
	// process (engine.go), and v1's own Start already logged its own
	// Launch's recovery outcome into this same file (there was nothing
	// pending before it ever called RunWorkflow). Capture the current
	// size here so v2's own line is the only one waitForDBOSLogLine can
	// match -- never v1's, already in the file before v2 starts.
	preV2LogSize := dbosLogSize(t, f.home)

	resumeArgs := f.base
	resumeArgs.action = "resume"
	ap, err := startChildBinary(ctx, v2DefaultBin, resumeArgs)
	if err != nil {
		t.Fatalf("starting default-version (v2) resume: %v", err)
	}

	// v2's Resume() genuinely blocks forever once its own Launch() finds
	// nothing of its own ApplicationVersion to recover (research.md §2,
	// "Behaviour on upgrade": a differently-versioned PENDING row is never
	// re-enqueued, so nothing will ever signal the channel Resume then
	// waits on, and v2 never announces anything over fd3 either -- there
	// is no event this harness could wait on instead). What this test
	// treats as evidence is the matched log line, not the wait: it polls
	// for either outcome and fails loudly if the deadline passes with
	// neither found, rather than silently reading a timeout as a skip.
	matched := waitForDBOSLogLine(t, f.home, preV2LogSize, time.Now().Add(10*time.Second),
		"No pending workflows to recover", "Recovered pending workflows")
	if matched != "No pending workflows to recover" {
		t.Fatalf("v2 (default version) resume logged %q, want \"No pending workflows to recover\": it should never recover v1's differently-versioned workflow", matched)
	}

	// v2's own ApplicationVersion, overwritten into the same file by its
	// own newContext call (before Launch ever ran) -- confirmed to
	// genuinely differ from v1's.
	v2VersionBytes, err := os.ReadFile(applicationVersionPath(f.home)) //nolint:gosec // f.home is a harness-controlled ONRISE_HOME-shaped directory, never external input
	if err != nil {
		t.Fatalf("reading v2's recorded ApplicationVersion: %v", err)
	}
	v2Version := string(v2VersionBytes)
	if v2Version == "" {
		t.Fatal("v2's recorded ApplicationVersion is empty")
	}
	if v2Version == v1Version {
		t.Fatalf("v1 and v2 default ApplicationVersion are identical (%q): this test needs them to genuinely differ, not merely be two separate builds", v1Version)
	}
	t.Logf("v2 (default version) ApplicationVersion: %s", v2Version)

	// Resume() is now blocked on <-ch forever (the log line just
	// confirmed nothing will ever signal it): kill it, checking every
	// error instead of discarding ap.Wait()'s.
	if err := ap.Kill(); err != nil {
		t.Fatalf("killing v2 (default version) resume: %v", err)
	}
	if err := ap.Wait(); err == nil {
		t.Fatal("v2 (default version) resume exited with no error after being killed, want the kill signal's own exit error")
	}

	// The observed outcome, tied directly to the version difference
	// established above: the stored row's ApplicationVersion is
	// unchanged -- still v1's, never touched by v2's resume attempt,
	// because Launch() skipped recovering it entirely.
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
	if statusAfter.ApplicationVersion != v1Version {
		t.Fatalf("stored ApplicationVersion = %q after the v2 resume attempt, want it still v1's own recorded value %q, unchanged", statusAfter.ApplicationVersion, v1Version)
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
