package harness

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/procs"
	"github.com/onrise-factory/runtime/internal/testkit/fakegithub/ghlog"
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

func TestExtractMarker(t *testing.T) {
	cases := []struct {
		name, body, want string
	}{
		{"present", "hello <!-- onrise:abc123 -->", "abc123"},
		{"present with extra spacing", "hello <!--onrise:abc123-->", "abc123"},
		{"absent", "hello, no marker here", ""},
		{"empty body", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ExtractMarker(tc.body); got != tc.want {
				t.Errorf("ExtractMarker(%q) = %q, want %q", tc.body, got, tc.want)
			}
		})
	}
}

func TestCheckI1_DuplicateMarkerInBody_Fails(t *testing.T) {
	log := openTestLog(t)
	if err := log.Append("comment", ghlog.CommentRecord{ID: "c1", Body: "a <!-- onrise:m1 -->"}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if err := log.Append("comment", ghlog.CommentRecord{ID: "c2", Body: "b <!-- onrise:m1 -->"}); err != nil {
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
	if err := log.Append("comment", ghlog.CommentRecord{ID: "c1", Body: "<!-- onrise:m1 -->"}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if err := log.Append("comment", ghlog.CommentRecord{ID: "c2", Body: "<!-- onrise:m2 -->"}); err != nil {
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

func TestCheckI1_NoMarkerAtAll_Passes(t *testing.T) {
	// A comment with no embedded marker at all carries nothing for I1 to
	// compare, and must not be treated as a collision with another
	// markerless comment.
	log := openTestLog(t)
	if err := log.Append("comment", ghlog.CommentRecord{ID: "c1", Body: "plain, no marker"}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if err := log.Append("comment", ghlog.CommentRecord{ID: "c2", Body: "also plain, no marker"}); err != nil {
		t.Fatalf("Append: %v", err)
	}

	ok, detail := CheckI1(log)
	if !ok {
		t.Errorf("CheckI1 ok = false, detail = %q, want true", detail)
	}
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...) //nolint:gosec // test-only: fixed git subcommands against a t.TempDir() path
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func initGitRepo(t *testing.T) (dir, commit string) {
	t.Helper()
	dir = t.TempDir()
	runGit(t, dir, "init", "-q")
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-q", "-m", "initial")
	commit = runGit(t, dir, "rev-parse", "HEAD")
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

func TestCheckI2_DirtyWorktreeAtBaseCommit_Fails(t *testing.T) {
	dir, commit := initGitRepo(t)
	// An uncommitted edit: HEAD still matches the base commit, but the
	// working tree itself is no longer clean.
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("dirty"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	ok, detail := CheckI2(dir, commit, "deadbeef", false)
	if ok {
		t.Fatalf("CheckI2 ok = true, want false (uncommitted change present)")
	}
	if detail == "" {
		t.Errorf("detail is empty, want an explanation naming the dirty worktree")
	}
}

func TestCheckI2_DirtyWorktree_NeedsReconcile_StillPasses(t *testing.T) {
	dir, _ := initGitRepo(t)
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("dirty"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	ok, detail := CheckI2(dir, "basesha", "resultsha", true)
	if !ok {
		t.Errorf("CheckI2 ok = false, detail = %q, want true (needs_reconcile allows any state)", detail)
	}
}

func writeCountedApprovals(t *testing.T, decisions ...ApprovalDecision) (home string) {
	t.Helper()
	home = t.TempDir()
	for _, d := range decisions {
		if err := RecordApprovalCounted(home, d); err != nil {
			t.Fatalf("RecordApprovalCounted: %v", err)
		}
	}
	return home
}

func TestCheckI3_ApproverCountedOnce_Passes(t *testing.T) {
	home := writeCountedApprovals(t,
		ApprovalDecision{Gate: "g1", Attempt: "a1", Approver: "alice", Approved: true},
		ApprovalDecision{Gate: "g1", Attempt: "a2", Approver: "alice", Approved: true},
	)

	ok, detail := CheckI3(home)
	if !ok {
		t.Errorf("CheckI3 ok = false, detail = %q, want true", detail)
	}
}

func TestCheckI3_SameApproverCountedTwiceForGateAttempt_Fails(t *testing.T) {
	home := writeCountedApprovals(t,
		ApprovalDecision{Gate: "g1", Attempt: "a1", Approver: "alice", Approved: true},
		ApprovalDecision{Gate: "g1", Attempt: "a1", Approver: "alice", Approved: true},
	)

	ok, detail := CheckI3(home)
	if ok {
		t.Fatalf("CheckI3 ok = true, want false")
	}
	if !containsAll(detail, "g1", "a1", "alice") {
		t.Errorf("detail = %q, want it to name gate g1, attempt a1 and approver alice", detail)
	}
}

func TestCheckI3_ObservesCountedRecord_NotDeliveryLog(t *testing.T) {
	// An engine may be handed the same decision twice by the transport
	// (e.g. a retried delivery) without that alone being a violation: I3
	// is about how many times the engine ITSELF counted it, which is what
	// the counted-approvals record (not a delivery log) reflects.
	home := writeCountedApprovals(t,
		ApprovalDecision{Gate: "g1", Attempt: "a1", Approver: "alice", Approved: true},
	)

	ok, detail := CheckI3(home)
	if !ok {
		t.Errorf("CheckI3 ok = false, detail = %q, want true (one counted record, regardless of delivery retries)", detail)
	}
}

func TestCheckI3_NoRecordAtAll_Passes(t *testing.T) {
	// I3 only forbids counting more than once; a decision that was
	// delivered but never counted (or never delivered at all) is not an
	// I3 violation.
	home := t.TempDir()

	ok, detail := CheckI3(home)
	if !ok {
		t.Errorf("CheckI3 ok = false, detail = %q, want true (no counted-approvals record at all)", detail)
	}
}

func TestApprovalCounted_RoundTrips(t *testing.T) {
	home := writeCountedApprovals(t, ApprovalDecision{Gate: "g1", Attempt: "a1", Approver: "alice", Approved: true})

	counted, err := ApprovalCounted(home, "g1", "a1", "alice")
	if err != nil {
		t.Fatalf("ApprovalCounted: %v", err)
	}
	if !counted {
		t.Errorf("ApprovalCounted = false, want true")
	}

	counted, err = ApprovalCounted(home, "g1", "a1", "bob")
	if err != nil {
		t.Fatalf("ApprovalCounted: %v", err)
	}
	if counted {
		t.Errorf("ApprovalCounted for a different approver = true, want false")
	}
}

func TestCheckI4_AlreadyRecovered_PassesImmediately(t *testing.T) {
	calls := 0
	poll := func() (string, error) {
		calls++
		return "waiting_approval", nil
	}

	start := time.Now()
	ok, detail := CheckI4(poll, 2*time.Second)
	elapsed := time.Since(start)

	if !ok {
		t.Errorf("CheckI4 ok = false, detail = %q, want true", detail)
	}
	if calls != 1 {
		t.Errorf("poll called %d times, want exactly 1 (no unnecessary waiting)", calls)
	}
	if elapsed > 200*time.Millisecond {
		t.Errorf("CheckI4 took %s to report an already-recovered status, want it to return immediately", elapsed)
	}
}

func TestCheckI4_RecoversPartwayThroughWindow_Passes(t *testing.T) {
	calls := 0
	poll := func() (string, error) {
		calls++
		if calls < 3 {
			return "queued", nil
		}
		return "running", nil
	}

	ok, detail := CheckI4(poll, 2*time.Second)
	if !ok {
		t.Errorf("CheckI4 ok = false, detail = %q, want true (recovered before the timeout)", detail)
	}
	if calls < 3 {
		t.Errorf("poll called %d times, want it to have kept polling until recovery", calls)
	}
}

func TestCheckI4_NeverRecovers_FailsAtTimeout(t *testing.T) {
	poll := func() (string, error) {
		return "queued", nil
	}

	start := time.Now()
	ok, detail := CheckI4(poll, 150*time.Millisecond)
	elapsed := time.Since(start)

	if ok {
		t.Fatalf("CheckI4 ok = true, want false (status never recovered)")
	}
	if detail == "" {
		t.Errorf("detail is empty, want a human-readable explanation")
	}
	if elapsed < 150*time.Millisecond {
		t.Errorf("CheckI4 returned after %s, want it to have waited out the full %s timeout before failing", elapsed, 150*time.Millisecond)
	}
}

func TestCheckI4_PollError_FailsWithDetail(t *testing.T) {
	poll := func() (string, error) {
		return "", fmt.Errorf("boom")
	}

	ok, detail := CheckI4(poll, 2*time.Second)
	if ok {
		t.Fatalf("CheckI4 ok = true, want false")
	}
	if !strings.Contains(detail, "boom") {
		t.Errorf("detail = %q, want it to mention the poll error", detail)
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

func TestCheckI5_MissingFile_Passes(t *testing.T) {
	// No procs.json at all means no process was ever recorded as
	// started for this iteration: vacuously compliant, not a failure to
	// clean one up.
	path := filepath.Join(t.TempDir(), "procs.json")

	ok, detail := CheckI5(path)
	if !ok {
		t.Errorf("CheckI5 ok = false, detail = %q, want true (no procs.json at all)", detail)
	}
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

func TestCheckI5_OversizedFile_RejectedNotCrashed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "procs.json")
	// Larger than CheckI5's own read bound; must be rejected cleanly
	// rather than read unbounded into memory.
	huge := make([]byte, maxProcsFileBytes+1024)
	for i := range huge {
		huge[i] = ' '
	}
	if err := os.WriteFile(path, huge, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	ok, detail := CheckI5(path)
	if ok {
		t.Fatalf("CheckI5 ok = true, want false for an oversized file")
	}
	if detail == "" {
		t.Errorf("detail is empty, want an explanation")
	}
}

func TestProcessAlive_ZombieTreatedAsNotAlive(t *testing.T) {
	// Spawn a child, let it exit without being reaped by us, and confirm
	// ProcessAlive reports it as not alive even while it is still a
	// zombie in the process table (its PID not yet reclaimed).
	cmd := exec.Command("true") //nolint:gosec // test-only: fixed, no attacker-controlled input
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	pid := cmd.Process.Pid

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !ProcessAlive(pid) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Errorf("ProcessAlive(%d) stayed true, want it to report false once the process exits (even as a zombie)", pid)
}

// --- generic, engine-neutral commits.json (I2) and procs.json (I5) paths ---

func TestLoadCommits_MissingFile_ReturnsNotExist(t *testing.T) {
	home := t.TempDir()
	if _, _, err := LoadCommits(home); !os.IsNotExist(err) {
		t.Errorf("LoadCommits on an empty home: err = %v, want os.IsNotExist", err)
	}
}

func TestRecordThenLoadCommits_RoundTrips(t *testing.T) {
	home := t.TempDir()
	if err := RecordCommits(home, "base123", "result456"); err != nil {
		t.Fatalf("RecordCommits: %v", err)
	}
	base, result, err := LoadCommits(home)
	if err != nil {
		t.Fatalf("LoadCommits: %v", err)
	}
	if base != "base123" || result != "result456" {
		t.Errorf("LoadCommits = (%q, %q), want (%q, %q)", base, result, "base123", "result456")
	}
}

func TestProcsPath_IsUnderHome(t *testing.T) {
	home := t.TempDir()
	got := ProcsPath(home)
	want := filepath.Join(home, "procs.json")
	if got != want {
		t.Errorf("ProcsPath(%q) = %q, want %q", home, got, want)
	}
}

// TestRecordCommits_EmptyHome_ErrorsAndWritesNothingToCWD is the
// regression for validHome: filepath.Join("", "commits.json") is simply
// "commits.json", a path relative to whatever the process's working
// directory happens to be -- not an error -- so RecordCommits("", ...)
// used to silently write a commits.json file into the package directory
// instead of failing. t.Chdir moves this test's own working directory
// into a fresh t.TempDir() first (never removing anything by a fixed
// relative path, here or in cleanup, so a real file sitting at that
// path elsewhere can never be mistaken for this test's own leftover and
// deleted): the assertion is that the directory stays empty, not that
// one particular name is absent from it. t.Chdir is incompatible with
// t.Parallel, so this test must stay (and must remain) non-parallel.
func TestRecordCommits_EmptyHome_ErrorsAndWritesNothingToCWD(t *testing.T) {
	t.Chdir(t.TempDir())

	if err := RecordCommits("", "base123", "result456"); err == nil {
		t.Fatal("RecordCommits(\"\", ...) = nil error, want an error rejecting the empty home")
	}

	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("os.Getwd: %v", err)
	}
	entries, err := os.ReadDir(cwd)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", cwd, err)
	}
	if len(entries) != 0 {
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		t.Errorf("RecordCommits(\"\", ...) left %d entries in the working directory, want none: %v", len(entries), names)
	}
}

// TestValidHome_RejectsRelative covers the other half of validHome: a
// relative home is just as dangerous as an empty one, since
// filepath.Join resolves it against the working directory too.
func TestValidHome_RejectsRelative(t *testing.T) {
	if err := RecordCommits("relative/path", "base", "result"); err == nil {
		t.Fatal("RecordCommits(\"relative/path\", ...) = nil error, want an error rejecting the relative home")
	}
}

// TestWrapKillErr_NilPassesThrough confirms the diagnostic wrapper added
// for KillLeftoverProcesses/KillProcessGroupUntilDead never turns a nil
// error (the ESRCH-tolerant, no-op success case every caller already
// filters for) into a non-nil one.
func TestWrapKillErr_NilPassesThrough(t *testing.T) {
	if err := wrapKillErr(nil, 4242, "agent"); err != nil {
		t.Fatalf("wrapKillErr(nil, ...) = %v, want nil", err)
	}
}

// TestWrapKillErr_AnnotatesWithoutLosingUnderlyingError is a fixture-only
// (no real signal sent) regression for the stub-missing-marker/K2 "Resume
// (fresh instance): operation not permitted" failure: a bare EPERM from
// KillLeftoverProcesses gave no way to tell which recorded pid or role it
// came from. wrapKillErr must add that context while still satisfying
// errors.Is against the original syscall error, so callers that check for
// a specific cause (none do today, but none must be prevented from doing
// so) are not broken, and the failure must still propagate -- never be
// swallowed -- so an uncertain cleanup still fails closed.
func TestWrapKillErr_AnnotatesWithoutLosingUnderlyingError(t *testing.T) {
	err := wrapKillErr(syscall.EPERM, 4242, "agent")
	if err == nil {
		t.Fatal("wrapKillErr(syscall.EPERM, ...) = nil, want a non-nil error")
	}
	if !errors.Is(err, syscall.EPERM) {
		t.Fatalf("wrapKillErr(%v) does not wrap the underlying error via errors.Is: %v", syscall.EPERM, err)
	}
	if !containsAll(err.Error(), "4242", "agent", "operation not permitted") {
		t.Errorf("wrapKillErr message %q missing pid, role or the underlying error text", err.Error())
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

// TestClassifyRole_KnownAgentRolePassesThrough confirms the one role this
// harness (and every Engine implementation's procs.json writer) ever
// actually records is preserved by classification, so existing
// diagnostics naming "agent" keep reading exactly as before.
func TestClassifyRole_KnownAgentRolePassesThrough(t *testing.T) {
	if got := classifyRole("agent"); got != "agent" {
		t.Errorf("classifyRole(%q) = %q, want %q", "agent", got, "agent")
	}
}

// TestClassifyRole_UnrecognizedOrMalformedRole_FallsBackToUnknown is the
// regression for treating procs.json's role field as untrusted: a role
// value this harness never itself wrote -- whether from a corrupted
// file, a future writer's typo, or bytes crafted to look like a path or
// embed control characters -- must classify to a fixed, safe fallback
// instead of flowing, verbatim, into a diagnostic message.
func TestClassifyRole_UnrecognizedOrMalformedRole_FallsBackToUnknown(t *testing.T) {
	for _, role := range []string{"", "AGENT", "agent ", "agent\x00evil", "../../etc/passwd", "secret-token-abc123"} {
		if got := classifyRole(role); got != "unknown" {
			t.Errorf("classifyRole(%q) = %q, want %q", role, got, "unknown")
		}
	}
}

// TestWrapKillErr_MalformedProcsRoleClassifiedNotLeaked is the
// end-to-end regression for KillLeftoverProcesses/wrapKillErr: a
// malformed or malicious procs.json role must never appear, raw, in the
// error message this harness logs and reports -- only its classification.
func TestWrapKillErr_MalformedProcsRoleClassifiedNotLeaked(t *testing.T) {
	malicious := "agent\x1b[31msecret-token-xyz"
	err := wrapKillErr(syscall.EPERM, 4242, classifyRole(malicious))
	if err == nil {
		t.Fatal("wrapKillErr(syscall.EPERM, ...) = nil, want a non-nil error")
	}
	if strings.Contains(err.Error(), "secret-token-xyz") {
		t.Errorf("wrapKillErr message %q leaked the raw procs.json role value", err.Error())
	}
	if !containsAll(err.Error(), "4242", "unknown", "operation not permitted") {
		t.Errorf("wrapKillErr message %q want pid, the classified role %q and the underlying error text", err.Error(), "unknown")
	}
}

// TestCleanupFailureClass_FromRealProducers is the regression for Factory
// #100's K2 cleanup classification gap, exercised against this package's
// own real error-producing functions (unsafePID, VerifySingleLeftover,
// VerifyGroupLeftover, wrapKillErr) rather than hand-constructed
// stand-ins: each must reduce to one of CleanupFailureClass's five fixed
// labels purely by the real producer's error type, never by matching any
// dynamic content (a pid, a path, a role) the error's own formatted text
// happens to carry (pass 1 review: a hand-built fmt.Errorf mimicking a
// producer's wording is not the same guarantee as the producer itself).
func TestCleanupFailureClass_FromRealProducers(t *testing.T) {
	t.Run("nil", func(t *testing.T) {
		if got := CleanupFailureClass(nil); got != "" {
			t.Errorf("CleanupFailureClass(nil) = %q, want \"\"", got)
		}
	})

	t.Run("unsafePID: invalid pid", func(t *testing.T) {
		if got, want := CleanupFailureClass(unsafePID(0)), "identity"; got != want {
			t.Errorf("CleanupFailureClass(unsafePID(0)) = %q, want %q", got, want)
		}
	})
	t.Run("unsafePID: own pid", func(t *testing.T) {
		if got, want := CleanupFailureClass(unsafePID(os.Getpid())), "identity"; got != want {
			t.Errorf("CleanupFailureClass(unsafePID(own pid)) = %q, want %q", got, want)
		}
	})

	withLookup := func(fn func(int) (procs.Identity, error)) func() {
		prev := procs.DefaultLookup
		procs.DefaultLookup = fn
		return func() { procs.DefaultLookup = prev }
	}
	withProbe := func(fn func(int) (bool, error)) func() {
		prev := processGroupLiveness
		processGroupLiveness = fn
		return func() { processGroupLiveness = prev }
	}

	t.Run("VerifySingleLeftover: lookup failure", func(t *testing.T) {
		defer withLookup(func(int) (procs.Identity, error) { return procs.Identity{}, errors.New("boom") })()
		_, err := VerifySingleLeftover(4242, 111)
		if got, want := CleanupFailureClass(err), "evidence"; got != want {
			t.Errorf("CleanupFailureClass(lookup failure) = %q, want %q", got, want)
		}
	})
	t.Run("VerifySingleLeftover: no recorded start time", func(t *testing.T) {
		defer withLookup(func(int) (procs.Identity, error) { return procs.Identity{PID: 4242, StartTime: 111}, nil })()
		_, err := VerifySingleLeftover(4242, 0)
		if got, want := CleanupFailureClass(err), "identity"; got != want {
			t.Errorf("CleanupFailureClass(no start time) = %q, want %q", got, want)
		}
	})
	t.Run("VerifySingleLeftover: reused pid", func(t *testing.T) {
		defer withLookup(func(int) (procs.Identity, error) { return procs.Identity{PID: 4242, StartTime: 222}, nil })()
		_, err := VerifySingleLeftover(4242, 111)
		if got, want := CleanupFailureClass(err), "identity"; got != want {
			t.Errorf("CleanupFailureClass(reused pid) = %q, want %q", got, want)
		}
	})

	t.Run("VerifyGroupLeftover: invalid start time, probe failure", func(t *testing.T) {
		defer withProbe(func(int) (bool, error) { return false, errors.New("boom") })()
		_, err := VerifyGroupLeftover(4242, 0)
		if got, want := CleanupFailureClass(err), "evidence"; got != want {
			t.Errorf("CleanupFailureClass(invalid start time, probe failure) = %q, want %q", got, want)
		}
	})
	t.Run("VerifyGroupLeftover: invalid start time, group alive", func(t *testing.T) {
		defer withProbe(func(int) (bool, error) { return true, nil })()
		_, err := VerifyGroupLeftover(4242, 0)
		if got, want := CleanupFailureClass(err), "identity"; got != want {
			t.Errorf("CleanupFailureClass(invalid start time, group alive) = %q, want %q", got, want)
		}
	})
	t.Run("VerifyGroupLeftover: leader lookup failure", func(t *testing.T) {
		defer withLookup(func(int) (procs.Identity, error) { return procs.Identity{}, errors.New("boom") })()
		_, err := VerifyGroupLeftover(4242, 111)
		if got, want := CleanupFailureClass(err), "evidence"; got != want {
			t.Errorf("CleanupFailureClass(leader lookup failure) = %q, want %q", got, want)
		}
	})
	t.Run("VerifyGroupLeftover: reused pid", func(t *testing.T) {
		defer withLookup(func(int) (procs.Identity, error) {
			return procs.Identity{PID: 4242, StartTime: 222, GroupID: 4242}, nil
		})()
		_, err := VerifyGroupLeftover(4242, 111)
		if got, want := CleanupFailureClass(err), "identity"; got != want {
			t.Errorf("CleanupFailureClass(reused pid, group) = %q, want %q", got, want)
		}
	})
	t.Run("VerifyGroupLeftover: no longer leads group", func(t *testing.T) {
		defer withLookup(func(int) (procs.Identity, error) { return procs.Identity{PID: 4242, StartTime: 111, GroupID: 1}, nil })()
		_, err := VerifyGroupLeftover(4242, 111)
		if got, want := CleanupFailureClass(err), "identity"; got != want {
			t.Errorf("CleanupFailureClass(no longer leads group) = %q, want %q", got, want)
		}
	})

	t.Run("wrapKillErr: agent-child role EPERM falls to other", func(t *testing.T) {
		if got, want := CleanupFailureClass(wrapKillErr(syscall.EPERM, 99, "agent-child")), "other"; got != want {
			t.Errorf("CleanupFailureClass(agent-child EPERM) = %q, want %q", got, want)
		}
	})
	t.Run("unrecognized", func(t *testing.T) {
		if got, want := CleanupFailureClass(errors.New("something this function was never written to expect")), "other"; got != want {
			t.Errorf("CleanupFailureClass(unrecognized) = %q, want %q", got, want)
		}
	})
}

// TestKillLeftoverProcesses_OversizedFileUnderDeadlineLikeHomeName is the
// regression for pass 1 review finding 2: the oversized-procs-file error
// (KillLeftoverProcesses, "%s is over the %d byte limit") interpolates
// procsPath, which is derived from ONRISE_HOME, directly into its
// message. Before this fix, CleanupFailureClass classified that message
// by searching its own text for fixed fragments, so a procsPath whose
// directory happened to contain another diagnostic's exact wording (here,
// "did not fully exit within", the deadline fragment) would flip the
// classification to "deadline" instead of the real cause, "evidence" (an
// oversized file). This writes a real oversized procs.json under exactly
// such a directory and drives the actual KillLeftoverProcesses function
// end to end, confirming the fixed, type-based CleanupFailureClass is
// immune to it.
func TestKillLeftoverProcesses_OversizedFileUnderDeadlineLikeHomeName(t *testing.T) {
	home := filepath.Join(t.TempDir(), "did not fully exit within 5s")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "procs.json")
	oversized := make([]byte, maxProcsFileBytes+1)
	if err := os.WriteFile(path, oversized, 0o600); err != nil {
		t.Fatal(err)
	}

	err := KillLeftoverProcesses(path, time.Second)
	if err == nil {
		t.Fatal("KillLeftoverProcesses(oversized file) = nil, want an error")
	}
	if got, want := CleanupFailureClass(err), "evidence"; got != want {
		t.Errorf("CleanupFailureClass(%v) = %q, want %q -- the embedded path text misclassified it", err, got, want)
	}
}

// TestTagCleanupFailure_NilPassesThrough confirms a successful cleanup
// (nil error) is never turned into a failure by tagging.
func TestTagCleanupFailure_NilPassesThrough(t *testing.T) {
	if err := TagCleanupFailure(nil); err != nil {
		t.Fatalf("TagCleanupFailure(nil) = %v, want nil", err)
	}
}

// TestTagCleanupFailure_AgentRoleEPermLeftUntouched is the regression for
// preserving classifyCleanupEPerm's existing, more detailed decomposition
// (role, pgid, errno=EPERM): the one shape wrapKillErr produces for the
// agent-role group entry must pass through TagCleanupFailure completely
// unmodified -- no "cleanup-stage=" prefix added -- so
// spike/harness/run.go's classifyCleanupEPerm still recognizes it exactly
// as it did before TagCleanupFailure existed.
func TestTagCleanupFailure_AgentRoleEPermLeftUntouched(t *testing.T) {
	original := wrapKillErr(syscall.EPERM, 4242, "agent")
	got := TagCleanupFailure(original)
	if got.Error() != original.Error() {
		t.Errorf("TagCleanupFailure(%v) = %v, want it unmodified", original, got)
	}
	if !errors.Is(got, syscall.EPERM) {
		t.Errorf("TagCleanupFailure(%v) = %v lost errors.Is(syscall.EPERM)", original, got)
	}
}

// TestTagCleanupFailure_AgentChildRoleGetsTagged covers wrapKillErr's
// "agent-child" shape (from stopRecordedChild), which classifyCleanupEPerm
// can never decompose -- its role enum only ever matches "agent": it must
// come back wrapped with a fixed "cleanup-stage=other: " prefix, with
// errors.Is still reaching syscall.EPERM through %w.
func TestTagCleanupFailure_AgentChildRoleGetsTagged(t *testing.T) {
	agentChild := wrapKillErr(syscall.EPERM, 99, "agent-child")
	got := TagCleanupFailure(agentChild)
	if !strings.HasPrefix(got.Error(), "cleanup-stage=other: ") {
		t.Errorf("TagCleanupFailure(%v) = %q, want it prefixed with cleanup-stage=other", agentChild, got)
	}
	if !errors.Is(got, syscall.EPERM) {
		t.Errorf("TagCleanupFailure(%v) = %v lost errors.Is(syscall.EPERM)", agentChild, got)
	}
}

// TestTagCleanupFailure_DeadlineGetsTagged exercises a real deadline
// failure from KillLeftoverProcesses itself through TagCleanupFailure,
// confirming it comes back wrapped with "cleanup-stage=deadline: " and
// that errors.Is/As still reach the real producer's own error. No
// process is spawned: procs.DefaultLookup is stubbed to always report a
// live, identity-matching process (so the entry never appears to exit)
// and signalPID to a no-op (so the kill attempt never errors on its
// own), which is enough for KillLeftoverProcesses's own retry loop to
// run out its deadline purely in-process.
func TestTagCleanupFailure_DeadlineGetsTagged(t *testing.T) {
	const fakePID = 2_000_000_001
	const fakeStart = 111

	prevLookup := procs.DefaultLookup
	procs.DefaultLookup = func(pid int) (procs.Identity, error) {
		return procs.Identity{PID: pid, StartTime: fakeStart}, nil
	}
	t.Cleanup(func() { procs.DefaultLookup = prevLookup })

	prevSignal := signalPID
	signalPID = func(int, syscall.Signal) error { return nil }
	t.Cleanup(func() { signalPID = prevSignal })

	path := writeProcEntries(t, procEntry{PID: fakePID, Role: "", StartTime: fakeStart})

	deadlineErr := KillLeftoverProcesses(path, 20*time.Millisecond)
	if deadlineErr == nil {
		t.Fatal("KillLeftoverProcesses with an always-alive stub = nil, want a deadline error")
	}

	got := TagCleanupFailure(deadlineErr)
	if !strings.HasPrefix(got.Error(), "cleanup-stage=deadline: ") {
		t.Errorf("TagCleanupFailure(%v) = %q, want it prefixed with cleanup-stage=deadline", deadlineErr, got)
	}
	if !errors.Is(got, deadlineErr) {
		t.Errorf("TagCleanupFailure(%v) = %v lost errors.Is to the original error", deadlineErr, got)
	}
}

// TestTagCleanupFailure_PathErrorWithAgentMarkerTextNotExempted is the
// regression for pass 1 review finding 1: TagCleanupFailure used to
// exempt any error whose formatted text merely contained the substring
// `(role="agent"):`, regardless of the error's real type or source. An
// *os.PathError from opening a path under a home directory whose name
// happens to embed that exact substring -- plausible, since ONRISE_HOME
// is never validated against it -- would then wrongly bypass
// classification and lose its real "evidence" diagnosis, exactly as if
// it were the one agent-role signal failure classifyCleanupEPerm already
// decomposes. The fixed, type-based check (a *signalFailureError whose
// role field is exactly "agent") cannot be fooled by any such text.
func TestTagCleanupFailure_PathErrorWithAgentMarkerTextNotExempted(t *testing.T) {
	pathErr := &os.PathError{
		Op:   "open",
		Path: `/home/x/(role="agent"): leftover/procs.json`,
		Err:  syscall.EPERM,
	}
	got := TagCleanupFailure(pathErr)
	if !strings.HasPrefix(got.Error(), "cleanup-stage=evidence: ") {
		t.Errorf("TagCleanupFailure(%v) = %q, want it prefixed with cleanup-stage=evidence, not exempted", pathErr, got)
	}
	if !errors.Is(got, syscall.EPERM) {
		t.Errorf("TagCleanupFailure(%v) = %v lost errors.Is(syscall.EPERM)", pathErr, got)
	}
}

// killDeadLeaderFixture wires procs.DefaultLookup so KillProcessGroupUntilDead
// sees pgid's leader as a verified, live identity on the very first two
// lookups (the function's initial check plus the loop's first pass, which
// sends exactly one signal) and as gone (procs.ErrProcessNotFound) on every
// lookup after that -- the point at which a real leader has just been
// killed. It also stubs signalPID so no real signal is ever sent, and
// counts how many times it is called.
func killDeadLeaderFixture(t *testing.T, pgid int) (signalCalls *int) {
	t.Helper()
	const startTime = 111

	var lookups int
	prevLookup := procs.DefaultLookup
	procs.DefaultLookup = func(pid int) (procs.Identity, error) {
		if pid != pgid {
			t.Fatalf("procs.DefaultLookup called with pid %d, want %d", pid, pgid)
		}
		lookups++
		if lookups <= 2 {
			return procs.Identity{PID: pgid, StartTime: startTime, GroupID: pgid}, nil
		}
		return procs.Identity{}, procs.ErrProcessNotFound
	}
	t.Cleanup(func() { procs.DefaultLookup = prevLookup })

	calls := 0
	prevSignal := signalPID
	signalPID = func(pid int, sig syscall.Signal) error {
		calls++
		return nil
	}
	t.Cleanup(func() { signalPID = prevSignal })

	return &calls
}

// killLeaderGoneBeforeAnySignalFixture wires procs.DefaultLookup so
// KillProcessGroupUntilDead's one-time top-level check sees pgid's leader
// as a verified, live identity, but the loop's very first lookup -- before
// any signal has ever been sent -- already reports it gone (the leader
// exited on its own in the window between the two lookups). It also stubs
// signalPID so a signal, if one were wrongly sent, would be caught and
// counted rather than silently succeeding.
func killLeaderGoneBeforeAnySignalFixture(t *testing.T, pgid int) (signalCalls *int) {
	t.Helper()
	const startTime = 111

	var lookups int
	prevLookup := procs.DefaultLookup
	procs.DefaultLookup = func(pid int) (procs.Identity, error) {
		if pid != pgid {
			t.Fatalf("procs.DefaultLookup called with pid %d, want %d", pid, pgid)
		}
		lookups++
		if lookups == 1 {
			return procs.Identity{PID: pgid, StartTime: startTime, GroupID: pgid}, nil
		}
		return procs.Identity{}, procs.ErrProcessNotFound
	}
	t.Cleanup(func() { procs.DefaultLookup = prevLookup })

	calls := 0
	prevSignal := signalPID
	signalPID = func(pid int, sig syscall.Signal) error {
		calls++
		return nil
	}
	t.Cleanup(func() { signalPID = prevSignal })

	return &calls
}

// TestKillProcessGroupUntilDead_LeaderGoneBeforeAnySignal_RefusesWithoutRetry
// is the regression for a reviewer finding on commit 699972c: the loop's
// very first lookup can itself find the leader already gone, before
// KillProcessGroupUntilDead has ever sent a signal (a race between the
// top-level check and the loop's first one). That case has no verified
// signal to justify bounded observation, so it must keep its original
// behavior exactly: one fresh liveness check, refusing immediately on
// anything but a confirmed-empty reading, never retried, and never
// signalling at all.
func TestKillProcessGroupUntilDead_LeaderGoneBeforeAnySignal_RefusesWithoutRetry(t *testing.T) {
	const pgid = 424206
	signalCalls := killLeaderGoneBeforeAnySignalFixture(t, pgid)

	prevLiveness := processGroupLiveness
	probes := 0
	processGroupLiveness = func(pid int) (bool, error) {
		probes++
		if probes == 1 {
			return true, nil // looks live on this one and only check
		}
		return false, nil // would, eventually, become empty -- must never be reached
	}
	t.Cleanup(func() { processGroupLiveness = prevLiveness })

	err := KillProcessGroupUntilDead(pgid, 500*time.Millisecond)
	if err == nil {
		t.Fatal("KillProcessGroupUntilDead() = nil, want an error: no signal was ever sent, so a live reading must refuse immediately, not retry toward a later empty one")
	}
	if probes != 1 {
		t.Fatalf("processGroupLiveness consulted %d times, want exactly 1 (no retrying before any signal was sent)", probes)
	}
	if *signalCalls != 0 {
		t.Fatalf("signalPID called %d times, want exactly 0 (leader was gone before any signal could be sent)", *signalCalls)
	}
}

// TestKillProcessGroupUntilDead_NoSignalAfterVerifiedLeaderExits is the
// regression for the K7 cancellation CI failure (job 158008385593,
// TestCancel_AnnouncesK7First_ThenStopsAgent, "group ... has live or
// unknown members but its verified leader has exited"): once the leader's
// identity has been verified and one signal already sent, losing the
// leader must not itself be treated as an error when the group is in fact
// already empty, and must never cause a second signal to be sent.
func TestKillProcessGroupUntilDead_NoSignalAfterVerifiedLeaderExits(t *testing.T) {
	const pgid = 424201
	signalCalls := killDeadLeaderFixture(t, pgid)

	prevLiveness := processGroupLiveness
	probes := 0
	processGroupLiveness = func(pid int) (bool, error) {
		probes++
		return false, nil
	}
	t.Cleanup(func() { processGroupLiveness = prevLiveness })

	if err := KillProcessGroupUntilDead(pgid, 200*time.Millisecond); err != nil {
		t.Fatalf("KillProcessGroupUntilDead() = %v, want nil", err)
	}
	if *signalCalls != 1 {
		t.Fatalf("signalPID called %d times, want exactly 1 (no re-signal after the verified leader exited)", *signalCalls)
	}
	if probes == 0 {
		t.Fatal("processGroupLiveness was never consulted after the leader exited")
	}
}

// TestKillProcessGroupUntilDead_TransientLiveThenEmptyAfterLeaderExit is the
// deterministic reproduction of the CI race itself: a scan taken right
// after the leader exits can transiently still see the group as live (the
// signalled processes have not finished dying yet). The fix must keep
// observing -- without ever signalling again -- until a later scan, still
// within the original deadline, confirms the group is empty.
func TestKillProcessGroupUntilDead_TransientLiveThenEmptyAfterLeaderExit(t *testing.T) {
	const pgid = 424202
	signalCalls := killDeadLeaderFixture(t, pgid)

	prevLiveness := processGroupLiveness
	probes := 0
	processGroupLiveness = func(pid int) (bool, error) {
		probes++
		if probes < 3 {
			return true, nil // transient: still looks live
		}
		return false, nil // now confirmed empty
	}
	t.Cleanup(func() { processGroupLiveness = prevLiveness })

	if err := KillProcessGroupUntilDead(pgid, 500*time.Millisecond); err != nil {
		t.Fatalf("KillProcessGroupUntilDead() = %v, want nil (should keep observing past a transient live scan)", err)
	}
	if probes < 3 {
		t.Fatalf("processGroupLiveness consulted %d times, want at least 3 (must retry past the transient live scan)", probes)
	}
	if *signalCalls != 1 {
		t.Fatalf("signalPID called %d times, want exactly 1 (observation must never send a new signal)", *signalCalls)
	}
}

// TestKillProcessGroupUntilDead_LiveThroughDeadlineAfterLeaderExit_Fails
// confirms the bounded-observation window is bounded: a group that never
// actually becomes empty within the original deadline must still be
// reported as a failure, not treated as success merely because the leader
// is gone.
func TestKillProcessGroupUntilDead_LiveThroughDeadlineAfterLeaderExit_Fails(t *testing.T) {
	const pgid = 424203
	signalCalls := killDeadLeaderFixture(t, pgid)

	prevLiveness := processGroupLiveness
	processGroupLiveness = func(pid int) (bool, error) {
		return true, nil // never goes empty
	}
	t.Cleanup(func() { processGroupLiveness = prevLiveness })

	start := time.Now()
	err := KillProcessGroupUntilDead(pgid, 40*time.Millisecond)
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("KillProcessGroupUntilDead() = nil, want an error (group stayed live through the deadline)")
	}
	if elapsed < 30*time.Millisecond {
		t.Fatalf("KillProcessGroupUntilDead() returned after %s, want it to have actually waited out close to the deadline instead of failing instantly", elapsed)
	}
	if *signalCalls != 1 {
		t.Fatalf("signalPID called %d times, want exactly 1 (no new signal while merely observing)", *signalCalls)
	}
}

// TestKillProcessGroupUntilDead_UnknownAfterLeaderExit_FailsClosedImmediately
// confirms that once the leader is gone, an observation that itself cannot
// determine liveness (processGroupLiveness returning an error) fails
// closed right away, rather than retrying it until the deadline.
func TestKillProcessGroupUntilDead_UnknownAfterLeaderExit_FailsClosedImmediately(t *testing.T) {
	const pgid = 424204
	signalCalls := killDeadLeaderFixture(t, pgid)

	probeErr := errors.New("process table unreadable")
	prevLiveness := processGroupLiveness
	probes := 0
	processGroupLiveness = func(pid int) (bool, error) {
		probes++
		return false, probeErr
	}
	t.Cleanup(func() { processGroupLiveness = prevLiveness })

	// A long deadline, so that "fails immediately" versus "fails only
	// once the deadline runs out" is provable without timing the call:
	// the exact probe count below is what distinguishes them.
	err := KillProcessGroupUntilDead(pgid, 3*time.Second)
	if err == nil {
		t.Fatal("KillProcessGroupUntilDead() = nil, want an error (liveness is unknown)")
	}
	if !errors.Is(err, probeErr) {
		t.Fatalf("KillProcessGroupUntilDead() = %v, want it to wrap the underlying probe error", err)
	}
	if probes != 1 {
		t.Fatalf("processGroupLiveness consulted %d times, want exactly 1 (an unknown reading must not be retried)", probes)
	}
	if *signalCalls != 1 {
		t.Fatalf("signalPID called %d times, want exactly 1 (no new signal on an unknown reading)", *signalCalls)
	}
}

// killGroupAlreadyEmptyViaESRCHFixture wires procs.DefaultLookup so the
// top-level check and the loop's one leader-verification lookup both see
// pgid's leader as a verified, live identity, but the group signal itself
// comes back ESRCH: kill(-pgid, ...) found no member of the group at all,
// meaning it was already fully empty at the moment of the call, not
// something this call's signal just killed. Any further
// procs.DefaultLookup call is a test failure: a kernel-confirmed-empty
// group must return immediately, never loop back to look the leader up
// again. signalDelay, if non-zero, is slept inside the signal call itself
// before it returns ESRCH, to let a test cross a short deadline during
// the syscall.
func killGroupAlreadyEmptyViaESRCHFixture(t *testing.T, pgid int, signalDelay time.Duration) (lookupCalls, signalCalls *int) {
	t.Helper()
	const startTime = 111

	lookups := 0
	prevLookup := procs.DefaultLookup
	procs.DefaultLookup = func(pid int) (procs.Identity, error) {
		if pid != pgid {
			t.Fatalf("procs.DefaultLookup called with pid %d, want %d", pid, pgid)
		}
		lookups++
		if lookups <= 2 {
			return procs.Identity{PID: pgid, StartTime: startTime, GroupID: pgid}, nil
		}
		t.Fatalf("procs.DefaultLookup called a 3rd time after an ESRCH-confirmed absence")
		return procs.Identity{}, procs.ErrProcessNotFound
	}
	t.Cleanup(func() { procs.DefaultLookup = prevLookup })

	calls := 0
	prevSignal := signalPID
	signalPID = func(pid int, sig syscall.Signal) error {
		calls++
		if signalDelay > 0 {
			time.Sleep(signalDelay)
		}
		return syscall.ESRCH
	}
	t.Cleanup(func() { signalPID = prevSignal })

	return &lookups, &calls
}

// TestKillProcessGroupUntilDead_ESRCHMeansAlreadyEmptyNotASignal is the
// regression for a reviewer finding on commit 1d27b55: killPID (and so
// KillProcessGroupUntilDead's group-signal call) returning a nil error
// does not mean a real signal reached a live process -- ESRCH on a group
// signal means the kernel found zero members, so the group was already
// empty before this call touched it. That must not be mistaken for a
// verified signal that would authorize observeGroupAbsence's tolerance
// for a later transient-looking live reading: it must return success
// immediately instead, consulting neither procs.DefaultLookup nor
// processGroupLiveness again. Its generous 500ms timeout, resolved near-
// instantly by the fixture, also makes this the on-time companion to
// TestKillProcessGroupUntilDead_LateESRCHAfterDeadlineRefuses below: a
// confirmation reached well within the deadline must still succeed.
func TestKillProcessGroupUntilDead_ESRCHMeansAlreadyEmptyNotASignal(t *testing.T) {
	const pgid = 424208
	lookupCalls, signalCalls := killGroupAlreadyEmptyViaESRCHFixture(t, pgid, 0)

	prevLiveness := processGroupLiveness
	probes := 0
	processGroupLiveness = func(int) (bool, error) {
		probes++
		return true, nil // must never be consulted
	}
	t.Cleanup(func() { processGroupLiveness = prevLiveness })

	if err := KillProcessGroupUntilDead(pgid, 500*time.Millisecond); err != nil {
		t.Fatalf("KillProcessGroupUntilDead() = %v, want nil (ESRCH on the group signal already proves it is empty)", err)
	}
	if *signalCalls != 1 {
		t.Fatalf("signalPID called %d times, want exactly 1", *signalCalls)
	}
	if *lookupCalls != 2 {
		t.Fatalf("procs.DefaultLookup called %d times, want exactly 2 (no further lookup once ESRCH confirmed absence)", *lookupCalls)
	}
	if probes != 0 {
		t.Fatalf("processGroupLiveness consulted %d times, want exactly 0 (ESRCH needs no extra liveness probe)", probes)
	}
}

// killGroupEPERMConfirmedAbsentFixture wires procs.DefaultLookup so the
// top-level check and the loop's one leader-verification lookup both see
// pgid's leader as a verified, live identity, the group signal itself
// comes back EPERM, and ResolveGroupSignalError's own EPERM fallback
// lookup (the 3rd procs.DefaultLookup call) then finds the leader gone --
// its own processGroupLiveness probe confirming the group is in fact
// empty. Any 4th procs.DefaultLookup call is a test failure: once that
// fallback has freshly confirmed absence, KillProcessGroupUntilDead must
// return immediately rather than loop back to look the leader up again.
// probeDelay, if non-zero, is slept inside that fallback's own
// processGroupLiveness probe before it reports empty, to let a test cross
// a short deadline during that confirmation.
func killGroupEPERMConfirmedAbsentFixture(t *testing.T, pgid int, probeDelay time.Duration) (lookupCalls, probeCalls, signalCalls *int) {
	t.Helper()
	const startTime = 111

	lookups := 0
	prevLookup := procs.DefaultLookup
	procs.DefaultLookup = func(pid int) (procs.Identity, error) {
		if pid != pgid {
			t.Fatalf("procs.DefaultLookup called with pid %d, want %d", pid, pgid)
		}
		lookups++
		if lookups <= 2 {
			return procs.Identity{PID: pgid, StartTime: startTime, GroupID: pgid}, nil
		}
		if lookups == 3 {
			return procs.Identity{}, procs.ErrProcessNotFound
		}
		t.Fatalf("procs.DefaultLookup called a 4th time after an EPERM-confirmed absence")
		return procs.Identity{}, procs.ErrProcessNotFound
	}
	t.Cleanup(func() { procs.DefaultLookup = prevLookup })

	calls := 0
	prevSignal := signalPID
	signalPID = func(pid int, sig syscall.Signal) error {
		calls++
		return syscall.EPERM
	}
	t.Cleanup(func() { signalPID = prevSignal })

	probes := 0
	prevLiveness := processGroupLiveness
	processGroupLiveness = func(int) (bool, error) {
		probes++
		if probeDelay > 0 {
			time.Sleep(probeDelay)
		}
		return false, nil
	}
	t.Cleanup(func() { processGroupLiveness = prevLiveness })

	return &lookups, &probes, &calls
}

// TestKillProcessGroupUntilDead_EPERMConfirmedAbsentIsNotASignal is the
// companion regression to the ESRCH case above: an EPERM that
// ResolveGroupSignalError's own fallback independently confirms as
// absent is, like ESRCH, a nil error from the group-signal attempt that
// delivered nothing. It must not be mistaken for a verified signal
// either, and must return success immediately without looping back for
// another lookup. Its generous 500ms timeout, resolved near-instantly by
// the fixture, also makes this the on-time companion to
// TestKillProcessGroupUntilDead_LateEPERMConfirmationAfterDeadlineRefuses
// below: a confirmation reached well within the deadline must still
// succeed.
func TestKillProcessGroupUntilDead_EPERMConfirmedAbsentIsNotASignal(t *testing.T) {
	const pgid = 424209
	lookupCalls, probeCalls, signalCalls := killGroupEPERMConfirmedAbsentFixture(t, pgid, 0)

	if err := KillProcessGroupUntilDead(pgid, 500*time.Millisecond); err != nil {
		t.Fatalf("KillProcessGroupUntilDead() = %v, want nil (ResolveGroupSignalError's fallback already confirmed the group empty)", err)
	}
	if *signalCalls != 1 {
		t.Fatalf("signalPID called %d times, want exactly 1", *signalCalls)
	}
	if *lookupCalls != 3 {
		t.Fatalf("procs.DefaultLookup called %d times, want exactly 3 (no extra lookup once EPERM-confirmed absence was established)", *lookupCalls)
	}
	if *probeCalls != 1 {
		t.Fatalf("processGroupLiveness consulted %d times, want exactly 1", *probeCalls)
	}
}

// TestKillProcessGroupUntilDead_LateESRCHAfterDeadlineRefuses is the
// regression for a reviewer finding on commit 9e42278: an ESRCH-confirmed
// absence returned success unconditionally, with no check against this
// call's own deadline. If the raw signal syscall itself runs long enough
// to cross the deadline before reporting ESRCH, the confirmation it
// carries arrives too late and must be refused, not accepted as a
// deadline bypass -- and, since nothing is signaled again on that
// refusal, no new signal and no new lookup follow it either.
func TestKillProcessGroupUntilDead_LateESRCHAfterDeadlineRefuses(t *testing.T) {
	const pgid = 424211
	lookupCalls, signalCalls := killGroupAlreadyEmptyViaESRCHFixture(t, pgid, 60*time.Millisecond)

	prevLiveness := processGroupLiveness
	probes := 0
	processGroupLiveness = func(int) (bool, error) {
		probes++
		return true, nil // must never be consulted for ESRCH
	}
	t.Cleanup(func() { processGroupLiveness = prevLiveness })

	err := KillProcessGroupUntilDead(pgid, 15*time.Millisecond)
	if err == nil {
		t.Fatal("KillProcessGroupUntilDead() = nil, want an error: ESRCH confirmed absence, but only after the deadline had already passed")
	}
	if *signalCalls != 1 {
		t.Fatalf("signalPID called %d times, want exactly 1 (no re-signal after a late refusal)", *signalCalls)
	}
	if *lookupCalls != 2 {
		t.Fatalf("procs.DefaultLookup called %d times, want exactly 2 (no further lookup after a late refusal)", *lookupCalls)
	}
	if probes != 0 {
		t.Fatalf("processGroupLiveness consulted %d times, want exactly 0", probes)
	}
}

// TestKillProcessGroupUntilDead_LateEPERMConfirmationAfterDeadlineRefuses
// is the EPERM-fallback companion to the ESRCH case above: the fallback's
// own processGroupLiveness probe, not the signal syscall, is what takes
// long enough to cross the deadline here, but the result must be refused
// just the same, with no re-signal and no further lookup.
func TestKillProcessGroupUntilDead_LateEPERMConfirmationAfterDeadlineRefuses(t *testing.T) {
	const pgid = 424212
	lookupCalls, probeCalls, signalCalls := killGroupEPERMConfirmedAbsentFixture(t, pgid, 60*time.Millisecond)

	err := KillProcessGroupUntilDead(pgid, 15*time.Millisecond)
	if err == nil {
		t.Fatal("KillProcessGroupUntilDead() = nil, want an error: EPERM-confirmed absence, but only after the deadline had already passed")
	}
	if *signalCalls != 1 {
		t.Fatalf("signalPID called %d times, want exactly 1 (no re-signal after a late refusal)", *signalCalls)
	}
	if *lookupCalls != 3 {
		t.Fatalf("procs.DefaultLookup called %d times, want exactly 3 (no further lookup after a late refusal)", *lookupCalls)
	}
	if *probeCalls != 1 {
		t.Fatalf("processGroupLiveness consulted %d times, want exactly 1", *probeCalls)
	}
}

// TestObserveGroupAbsence_ProbeCrossingDeadlineNeverPasses is the
// regression for a reviewer finding on commit 1d27b55: observeGroupAbsence
// checked the deadline only before deciding whether to retry, not after
// accepting a reading -- so a liveness probe that itself takes long enough
// to return only after the deadline has already passed could still report
// the group empty and be accepted as success. That must never pass: an
// empty reading that only arrives once the deadline is already behind it
// is as untrustworthy, for this call's purposes, as never getting a
// reading at all.
func TestObserveGroupAbsence_ProbeCrossingDeadlineNeverPasses(t *testing.T) {
	const pgid = 424210
	deadline := time.Now().Add(15 * time.Millisecond)

	prevLiveness := processGroupLiveness
	probes := 0
	processGroupLiveness = func(int) (bool, error) {
		probes++
		time.Sleep(60 * time.Millisecond) // the probe itself crosses the deadline
		return false, nil                 // reports empty, but only after the deadline has passed
	}
	t.Cleanup(func() { processGroupLiveness = prevLiveness })

	if err := observeGroupAbsence(pgid, deadline); err == nil {
		t.Fatal("observeGroupAbsence() = nil, want an error: an empty reading arriving only after the deadline must never pass")
	}
	if probes != 1 {
		t.Fatalf("processGroupLiveness consulted %d times, want exactly 1", probes)
	}
}
