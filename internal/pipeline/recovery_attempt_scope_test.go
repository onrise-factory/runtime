package pipeline

import (
	"bufio"
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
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

// TestReopen_RealRestartPathReplaysTheExactAttemptThroughANewEngine
// proves the positive path against a genuine crash: an in-process
// "crash" never releases the original Engine's executor lock, so
// recoverInactiveExecutors refuses to touch it -- the CI failure this
// test originally hit. The original therefore runs as a subprocess
// (ONRISE_PIPELINE_TEST_CRASH_HOME set), killed outright; a second,
// independent *Pipeline then picks the attempt back up.
func TestReopen_RealRestartPathReplaysTheExactAttemptThroughANewEngine(t *testing.T) {
	if home := os.Getenv("ONRISE_PIPELINE_TEST_CRASH_HOME"); home != "" {
		runCrashingOriginalForTest(t, home)
		return
	}

	ctx := context.Background()
	home, _, manager := repoFixture(t)
	load := LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "write", Prompt: "write"}}}}}

	cmd := exec.Command(os.Args[0], "-test.run=^TestReopen_RealRestartPathReplaysTheExactAttemptThroughANewEngine$") //nolint:gosec // invokes this test binary only, with a fixed test selector
	cmd.Env = append(os.Environ(), "ONRISE_PIPELINE_TEST_CRASH_HOME="+home)
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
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

	// A genuine crash: kill it outright, never Close.
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()

	store, err := sqlite.Open(ctx, sqlite.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	restarted, err := New(Options{Home: home, Store: store, Worktrees: manager, Agent: &editingAgent{edit: true}, GitHub: &githubSpy{}, Owner: "o", Repo: "r", BaseBranch: "main", PRTitle: "title", IssueNumber: 1})
	if err != nil {
		t.Fatal(err)
	}
	attempt := core.Attempt{ID: core.AttemptID(attemptID), BaseCommit: base, StartedAt: time.Now().UTC()}
	eng, err := restarted.Reopen(ctx, load, "run1", attempt)
	if err != nil {
		t.Fatalf("Reopen: %v", err)
	}
	defer func() { _ = eng.Close() }()
	if err := eng.Recover(ctx); err != nil {
		t.Fatalf("Recover: %v", err)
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
}

// runCrashingOriginalForTest is the child-process half of the test
// above: rebuilds the worktree.Manager over repoFixture's layout
// (a separate process shares no Go objects), starts the attempt,
// reports its ID and base commit on stdout, then blocks until killed.
func runCrashingOriginalForTest(t *testing.T, home string) {
	t.Helper()
	ctx := context.Background()
	source := filepath.Join(filepath.Dir(home), "source")
	manager, err := worktree.New(source, worktree.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	store, err := sqlite.Open(ctx, sqlite.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	load := LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "write", Prompt: "write"}}}}}
	stuck := &blockingAgent{entered: make(chan core.StepInput, 1), release: make(chan struct{})}
	original, err := New(Options{Home: home, Store: store, Worktrees: manager, Agent: stuck, GitHub: &githubSpy{}, Owner: "o", Repo: "r", BaseBranch: "main", PRTitle: "title", IssueNumber: 1})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = original.Run(ctx, load, "run1", "HEAD") }()

	var input core.StepInput
	select {
	case input = <-stuck.entered:
	case <-time.After(10 * time.Second):
		t.Fatal("original executor was not entered")
	}
	if input.WorkDir == "" {
		t.Fatal("original executor saw no work dir")
	}
	db, err := sql.Open("sqlite", filepath.Join(home, "onrise.db"))
	if err != nil {
		t.Fatal(err)
	}
	var attemptID, base string
	if err := db.QueryRow("SELECT id, base_commit FROM attempts WHERE run_id = ?", "run1").Scan(&attemptID, &base); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(os.Stdout, "READY %s %s\n", attemptID, base); err != nil {
		t.Fatal(err)
	}
	<-stuck.release // never closed: the parent kills this process first.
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
