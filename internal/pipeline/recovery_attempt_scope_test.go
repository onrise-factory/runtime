package pipeline

import (
	"bufio"
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	blobfs "github.com/onrise-factory/runtime/internal/blob/fs"
	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/executor"
	"github.com/onrise-factory/runtime/internal/executor/host"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
	"github.com/onrise-factory/runtime/internal/worktree"
)

type callCountingExecutor struct {
	steps []string
	calls []core.StepInput
}

func (e *callCountingExecutor) Run(_ context.Context, input core.StepInput) (core.StepResult, error) {
	e.calls = append(e.calls, input)
	return core.StepResult{Status: core.StepSucceeded}, nil
}
func (e *callCountingExecutor) ManagedLaunchSteps() []string { return e.steps }

// TestAttemptScopedExecutor_RejectsMismatchedInputBeforeDelegating proves
// the executor Reopen hands to engine.Open never delegates for a
// mismatched run or attempt.
func TestAttemptScopedExecutor_RejectsMismatchedInputBeforeDelegating(t *testing.T) {
	inner := &callCountingExecutor{steps: []string{"0/run_agent", "1/run_agent"}}
	scoped := &attemptScopedExecutor{runID: "run-a", attemptID: "attempt-a", inner: inner}

	for _, tc := range []struct {
		name  string
		input core.StepInput
	}{
		{"wrong run, matching attempt", core.StepInput{RunID: "run-b", AttemptID: "attempt-a"}},
		{"matching run, wrong attempt", core.StepInput{RunID: "run-a", AttemptID: "attempt-b"}},
		{"both wrong", core.StepInput{RunID: "run-b", AttemptID: "attempt-b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := scoped.Run(context.Background(), tc.input); err == nil {
				t.Fatal("want an error for a mismatched attempt, got nil")
			}
			if len(inner.calls) != 0 {
				t.Fatalf("inner.Run was called %d times for a mismatched attempt; it must never be delegated to before the identity check passes", len(inner.calls))
			}
		})
	}

	match := core.StepInput{RunID: "run-a", AttemptID: "attempt-a", WorkDir: "/work"}
	if _, err := scoped.Run(context.Background(), match); err != nil {
		t.Fatalf("Run with matching run/attempt: %v", err)
	}
	if len(inner.calls) != 1 || inner.calls[0].RunID != match.RunID || inner.calls[0].AttemptID != match.AttemptID || inner.calls[0].WorkDir != match.WorkDir {
		t.Fatalf("inner.calls = %+v, want exactly one call with %+v", inner.calls, match)
	}

	if got := scoped.ManagedLaunchSteps(); len(got) != 2 || got[0] != "0/run_agent" || got[1] != "1/run_agent" {
		t.Fatalf("ManagedLaunchSteps() = %v, want inner's own two-stage manifest passed through", got)
	}
}

// TestAttemptScopedExecutor_NoManagedLaunchStepsWhenInnerHasNone proves
// the passthrough itself never fabricates a manifest inner doesn't have.
func TestAttemptScopedExecutor_NoManagedLaunchStepsWhenInnerHasNone(t *testing.T) {
	scoped := &attemptScopedExecutor{runID: "run-a", attemptID: "attempt-a", inner: &blockingAgentExecutorAdapter{}}
	if got := scoped.ManagedLaunchSteps(); got != nil {
		t.Fatalf("ManagedLaunchSteps() = %v, want nil when inner reports none", got)
	}
}

type blockingAgentExecutorAdapter struct{}

func (blockingAgentExecutorAdapter) Run(context.Context, core.StepInput) (core.StepResult, error) {
	return core.StepResult{Status: core.StepSucceeded}, nil
}

// crashTestClaudeScript answers --version, records each real invocation to
// ONRISE_PIPELINE_TEST_INVOCATIONS, sleeps 1s after EOF (observable
// mid-launch), then reports success.
const crashTestClaudeScript = "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo fake-1; exit 0; fi\n" +
	"cat >/dev/null\necho x >> \"$ONRISE_PIPELINE_TEST_INVOCATIONS\"\nsleep 1\n" +
	"echo changed > change.txt\necho '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"ok\"}'\n"

func mustErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// invocationCount counts crashTestClaudeScript's own real invocations
// (never its --version probe) recorded at path: the negative control
// that replay genuinely re-ran the real agent, not a skipped or
// fabricated proof.
func invocationCount(t *testing.T, path string) int {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // test-owned temp path
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return 0
	}
	return len(strings.Split(trimmed, "\n"))
}

// tryReadLaunchRecordForTest reads attemptID's one real launch
// directory's ownership record, or the zero Record if it doesn't
// exist yet or can't be read -- for a caller that's itself polling.
func tryReadLaunchRecordForTest(home, attemptID string) ownership.Record {
	dir, err := ownership.LaunchDir(home, attemptID, "0/run_agent")
	if err != nil {
		return ownership.Record{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	lock, err := ownership.Acquire(ctx, dir)
	if err != nil {
		return ownership.Record{}
	}
	defer func() { _ = lock.Close() }()
	record, _ := lock.Read()
	return record
}

// readLaunchRecordForTest is tryReadLaunchRecordForTest for a caller
// that already knows the record must exist: it fails the test
// otherwise, rather than silently comparing against a zero Record.
func readLaunchRecordForTest(t *testing.T, home, attemptID string) ownership.Record {
	t.Helper()
	dir, err := ownership.LaunchDir(home, attemptID, "0/run_agent")
	mustErr(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	lock, err := ownership.Acquire(ctx, dir)
	mustErr(t, err)
	defer func() { _ = lock.Close() }()
	record, err := lock.Read()
	mustErr(t, err)
	return record
}

// realFencedHostAgentForTest is the one sanctioned bridge: NewFencedHostAgent over executor.Select(0, ...).
func realFencedHostAgentForTest(t *testing.T, home, claudeDir string) FencedHostAgent {
	t.Helper()
	t.Setenv("PATH", claudeDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	blobs, err := blobfs.New(blobfs.WithRoot(home))
	mustErr(t, err)
	t.Cleanup(func() { _ = blobs.Close() })
	selected, err := executor.Select(0, blobs, home)
	mustErr(t, err)
	// executor.Select(0, ...) always returns a *host.Executor.
	agent, err := NewFencedHostAgent(selected.(*host.Executor))
	mustErr(t, err)
	return agent
}

// TestReopen_RealRestartPathReplaysTheExactAttemptThroughANewEngine proves the real managed drain-proof
// replay path, never an unmanaged substitute: both halves use FencedHostAgent, so the original's real agent
// and its detached helper survive the parent's SIGKILL; a second *Pipeline replays via Reopen+Recover alone.
// Before interrupting it, a deterministic barrier on the real ownership record -- not an elapsed-time guess --
// proves the launch genuinely active and the attempt genuinely incomplete; after replay succeeds, the same
// launch directory's record must show the identical helper now fenced, and the script's own invocation count
// must show a second real run: either failing would mean this test could pass on a skipped or fabricated proof.
func TestReopen_RealRestartPathReplaysTheExactAttemptThroughANewEngine(t *testing.T) {
	counterPath := filepath.Join(t.TempDir(), "invocations")
	if home := os.Getenv("ONRISE_PIPELINE_TEST_CRASH_HOME"); home != "" {
		runCrashingOriginalForTest(t, home, os.Getenv("ONRISE_PIPELINE_TEST_CLAUDE_DIR"), os.Getenv("ONRISE_PIPELINE_TEST_INVOCATIONS"))
		return
	}
	if runtime.GOOS == "darwin" { // no subreaper equivalent; see TestVerifyLaunchReplaySafe_DrainProofFencesCrossedAuthorizationLaunch
		t.Skip("drain-proof full coverage is linux-only")
	}
	ctx := context.Background()
	home, _, manager := repoFixture(t)
	load := LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "write", Prompt: "write"}}}}}
	launcherDir := t.TempDir()
	mustErr(t, os.WriteFile(filepath.Join(launcherDir, "claude"), []byte(crashTestClaudeScript), 0o700))             //nolint:gosec // temp launcher must be executable, no credential
	cmd := exec.Command(os.Args[0], "-test.run=^TestReopen_RealRestartPathReplaysTheExactAttemptThroughANewEngine$") //nolint:gosec // this binary only, fixed selector
	cmd.Env = append(os.Environ(),
		"ONRISE_PIPELINE_TEST_CRASH_HOME="+home, "ONRISE_PIPELINE_TEST_CLAUDE_DIR="+launcherDir, "ONRISE_PIPELINE_TEST_INVOCATIONS="+counterPath)
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	mustErr(t, err)
	mustErr(t, cmd.Start())
	ready := make(chan string, 1)
	go func() { line, _ := bufio.NewReader(stdout).ReadString('\n'); ready <- line }()
	var attemptID, base string
	select {
	case line := <-ready:
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[0] != "READY" {
			t.Fatalf("original process startup: %q", line)
		}
		attemptID, base = fields[1], fields[2]
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		t.Fatal("original process did not report readiness")
	}
	// Independently re-read the real launch record rather than trust
	// the child's own READY line: the exact identity a successful
	// replay must later show fenced, unchanged.
	preKill := readLaunchRecordForTest(t, home, attemptID)
	if preKill.Phase != ownership.RunningPhase || preKill.AgentPID <= 0 {
		t.Fatalf("pre-kill ownership record = %+v, want a running, agent-bound real launch", preKill)
	}
	if n := invocationCount(t, counterPath); n != 1 {
		t.Fatalf("invocation count = %d before the crash, want exactly 1 (the original's one real launch)", n)
	}
	// Genuine crash mid-launch: kill outright, never Close.
	mustErr(t, cmd.Process.Kill())
	_ = cmd.Wait()
	store, err := sqlite.Open(ctx, sqlite.WithRoot(home))
	mustErr(t, err)
	defer func() { _ = store.Close() }()
	t.Setenv("ONRISE_PIPELINE_TEST_INVOCATIONS", counterPath)
	agent := realFencedHostAgentForTest(t, home, launcherDir)
	restarted, err := New(Options{Home: home, Store: store, Worktrees: manager, Agent: agent, GitHub: &githubSpy{}, Owner: "o", Repo: "r", BaseBranch: "main", PRTitle: "title", IssueNumber: 1})
	mustErr(t, err)
	attempt := core.Attempt{ID: core.AttemptID(attemptID), BaseCommit: base, StartedAt: time.Now().UTC()}
	eng, err := restarted.Reopen(ctx, load, "run1", attempt)
	mustErr(t, err)
	defer func() { _ = eng.Close() }()
	mustErr(t, eng.Recover(ctx))
	// Recover's own admission check (proveManagedLaunches) fences the
	// original launch synchronously, before the replay it then starts
	// re-Reserves that exact directory for its own second real launch:
	// read it right now, the only moment this directory still holds
	// the original's identity, to prove the admission that let replay
	// proceed really did verify this exact helper, not a fabricated
	// or mismatched one.
	postAdmission := readLaunchRecordForTest(t, home, attemptID)
	if postAdmission.Phase != ownership.Fenced || postAdmission.Nonce != preKill.Nonce ||
		postAdmission.HelperPID != preKill.HelperPID || postAdmission.AgentPID != preKill.AgentPID {
		t.Fatalf("ownership record right after Recover = %+v, want the exact pre-kill launch (%+v) now fenced", postAdmission, preKill)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		run := getRecoveryRun(t, restarted)
		if run.State == core.RunSucceeded {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("run state = %q after waiting for the restarted engine to replay attempt %s, want %q", run.State, attemptID, core.RunSucceeded)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n := invocationCount(t, counterPath); n != 2 {
		t.Fatalf("invocation count = %d after a succeeded replay, want exactly 2 (the crashed original plus one genuine second real run)", n)
	}
}

// runCrashingOriginalForTest is the child half above: launches the real FencedHostAgent bridge, waits for its
// own ownership record to prove the real agent genuinely active (never an elapsed-time guess), confirms the
// attempt is still genuinely incomplete, reports the attempt on stdout, then blocks until killed.
func runCrashingOriginalForTest(t *testing.T, home, claudeDir, counterPath string) {
	t.Helper()
	ctx := context.Background()
	manager, err := worktree.New(filepath.Join(filepath.Dir(home), "source"), worktree.WithRoot(home))
	mustErr(t, err)
	store, err := sqlite.Open(ctx, sqlite.WithRoot(home))
	mustErr(t, err)
	load := LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "write", Prompt: "write"}}}}}
	agent := realFencedHostAgentForTest(t, home, claudeDir)
	original, err := New(Options{Home: home, Store: store, Worktrees: manager, Agent: agent, GitHub: &githubSpy{}, Owner: "o", Repo: "r", BaseBranch: "main", PRTitle: "title", IssueNumber: 1})
	mustErr(t, err)
	go func() { _, _ = original.Run(ctx, load, "run1", "HEAD") }()
	var attemptID, base string
	deadline := time.Now().Add(10 * time.Second)
	for attemptID == "" {
		if db, dberr := sql.Open("sqlite", filepath.Join(home, "onrise.db")); dberr == nil {
			_ = db.QueryRow("SELECT id, base_commit FROM attempts WHERE run_id = ?", "run1").Scan(&attemptID, &base)
			_ = db.Close()
		}
		if attemptID == "" {
			if time.Now().After(deadline) {
				t.Fatal("original attempt was never recorded")
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	// Deterministic barrier: the real launch's own ownership record
	// reaching a running, agent-bound state, not an elapsed-time guess.
	for {
		if record := tryReadLaunchRecordForTest(home, attemptID); record.Phase == ownership.RunningPhase && record.AgentPID > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("original's real managed launch never reached a running, agent-bound ownership record")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// The ownership record goes Running the instant the real process
	// starts, which can race the script's own first line consuming
	// the prompt: poll the invocation count too, rather than assume
	// the two happen in the same instant.
	for invocationCount(t, counterPath) != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("invocation count never reached 1 once the real launch was active")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Negative control: the real agent must still be genuinely
	// mid-run -- interrupting it once it has already finished would
	// prove nothing about replay.
	if _, err := os.Stat(filepath.Join(home, "worktrees", "run1", "change.txt")); !os.IsNotExist(err) { //nolint:gosec // home is the test's own fixture root
		t.Fatalf("change.txt already present (stat err=%v): the real agent must still be mid-run when interrupted", err)
	}
	_, err = fmt.Fprintf(os.Stdout, "READY %s %s\n", attemptID, base)
	mustErr(t, err)
	select {} // never returns; the parent kills this process first.
}

// TestReopen_RejectsAttemptNotPersistedUnderGivenRun proves a wrong
// run ID, wrong base commit, or unrecorded attempt ID is each refused
// before BindGeneration or engine.Open runs. The matching positive
// case is covered by the restart-path test above.
func TestReopen_RejectsAttemptNotPersistedUnderGivenRun(t *testing.T) {
	ctx := context.Background()
	home, _, manager := repoFixture(t)
	store, err := sqlite.Open(ctx, sqlite.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	p, err := New(Options{Home: home, Store: store, Worktrees: manager, Agent: &editingAgent{edit: true}, GitHub: &githubSpy{}, Owner: "o", Repo: "r", BaseBranch: "main", PRTitle: "title", IssueNumber: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.WithTx(ctx, func(tx core.StoreTx) error {
		if err := tx.CreateRun(ctx, core.Run{ID: "run-real", Factory: "demo", State: core.RunQueued, CreatedAt: time.Now().UTC(), Version: 1}); err != nil {
			return err
		}
		return tx.RecordAttemptIntent(ctx, "run-real", core.Attempt{ID: "attempt-real", BaseCommit: "deadbeef", StartedAt: time.Now().UTC()})
	}); err != nil {
		t.Fatal(err)
	}
	load := LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "write", Prompt: "write"}}}}}

	for _, tc := range []struct {
		name    string
		runID   string
		attempt core.Attempt
	}{
		{"wrong run ID", "run-other", core.Attempt{ID: "attempt-real", BaseCommit: "deadbeef", StartedAt: time.Now().UTC()}},
		{"wrong base commit", "run-real", core.Attempt{ID: "attempt-real", BaseCommit: "wrong-base", StartedAt: time.Now().UTC()}},
		{"attempt never persisted", "run-real", core.Attempt{ID: "attempt-ghost", BaseCommit: "deadbeef", StartedAt: time.Now().UTC()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if eng, err := p.Reopen(ctx, load, tc.runID, tc.attempt); err == nil {
				_ = eng.Close()
				t.Fatal("want an error for a runID/attempt pairing this home never persisted together")
			}
		})
	}
}
