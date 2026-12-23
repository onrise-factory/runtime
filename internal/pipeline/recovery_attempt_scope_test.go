package pipeline

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	blobfs "github.com/onrise-factory/runtime/internal/blob/fs"
	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/executor"
	"github.com/onrise-factory/runtime/internal/executor/host"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/procs"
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
// the executor Reopen hands engine.Open never delegates a mismatched run.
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
// ONRISE_PIPELINE_TEST_INVOCATIONS, then blocks until
// ONRISE_PIPELINE_TEST_PROCEED exists before reporting success -- a fixed
// sleep would race the parent's own kill. The 200*50ms bound is a leak
// guard only, for a test that aborts before creating the file. When
// ONRISE_PIPELINE_TEST_PROBE_SNAPSHOT is set, --version also copies the
// current record there before exiting -- happens-before, since
// procs.launch.go sends "prepared" (unblocking this attempt's Reserve)
// only once this process has actually exited.
const crashTestClaudeScript = "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then\n" +
	"if [ -n \"$ONRISE_PIPELINE_TEST_PROBE_SNAPSHOT\" ]; then cp \"$ONRISE_PIPELINE_TEST_RECORD_PATH\" \"$ONRISE_PIPELINE_TEST_PROBE_SNAPSHOT\" 2>/dev/null; fi\n" +
	"echo fake-1; exit 0; fi\n" +
	"cat >/dev/null\necho x >> \"$ONRISE_PIPELINE_TEST_INVOCATIONS\"\n" +
	"i=0\nwhile [ ! -f \"$ONRISE_PIPELINE_TEST_PROCEED\" ] && [ \"$i\" -lt 200 ]; do sleep 0.05; i=$((i+1)); done\n" +
	"echo changed > change.txt\necho '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"ok\"}'\n"

func mustErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// invocationCount counts crashTestClaudeScript's own real invocations
// (never its --version probe) recorded at path.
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

// tryReadLaunchRecordForTest reads attemptID's launch record, or the
// zero Record if missing or unreadable -- for a polling caller.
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

// readLaunchRecordForTest fails the test if the record doesn't exist,
// rather than silently comparing against a zero Record.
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

// TestReopen_RealRestartPathReplaysTheExactAttemptThroughANewEngine proves
// the real managed drain-proof replay path: both halves use
// FencedHostAgent, so the original's agent and helper survive SIGKILL; a
// second *Pipeline replays via Reopen+Recover alone. Proof the original
// drained before replay comes from the replay's own probe, read at a
// moment nothing else can be mutating it, never from re-reading the one
// launch directory a concurrent replay can already have re-reserved.
func TestReopen_RealRestartPathReplaysTheExactAttemptThroughANewEngine(t *testing.T) {
	counterPath := filepath.Join(t.TempDir(), "invocations")
	proceedPath := filepath.Join(t.TempDir(), "proceed")
	// proceedPath2 gates only the replay's second invocation.
	proceedPath2 := filepath.Join(t.TempDir(), "proceed2")
	if home := os.Getenv("ONRISE_PIPELINE_TEST_CRASH_HOME"); home != "" {
		runCrashingOriginalForTest(t, home, os.Getenv("ONRISE_PIPELINE_TEST_CLAUDE_DIR"), os.Getenv("ONRISE_PIPELINE_TEST_INVOCATIONS"), []csfs.Stage{{Name: "write", Prompt: "write"}})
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
		"ONRISE_PIPELINE_TEST_CRASH_HOME="+home, "ONRISE_PIPELINE_TEST_CLAUDE_DIR="+launcherDir,
		"ONRISE_PIPELINE_TEST_INVOCATIONS="+counterPath, "ONRISE_PIPELINE_TEST_PROCEED="+proceedPath)
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	mustErr(t, err)
	mustErr(t, cmd.Start())
	// Registered immediately so every exit, t.Fatal included, still kills
	// and reaps the orchestrator exactly once (sync.Once).
	var killOrchestrator sync.Once
	killOrchestratorOnce := func() { killOrchestrator.Do(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }) }
	t.Cleanup(killOrchestratorOnce)
	var attemptID, base string
	t.Cleanup(func() {
		if attemptID == "" {
			return
		}
		record := tryReadLaunchRecordForTest(home, attemptID)
		if record.HelperPID <= 0 {
			return
		}
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = procs.StopIdentity(stopCtx, procs.Identity{PID: record.HelperPID, StartTime: record.HelperStart, GroupID: record.HelperPID}, procs.StopOptions{})
	})
	ready := make(chan string, 1)
	go func() { line, _ := bufio.NewReader(stdout).ReadString('\n'); ready <- line }()
	select {
	case line := <-ready:
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[0] != "READY" {
			t.Fatalf("original process startup: %q", line)
		}
		attemptID, base = fields[1], fields[2]
	case <-time.After(10 * time.Second):
		t.Fatal("original process did not report readiness")
	}
	preKill := readLaunchRecordForTest(t, home, attemptID) // never trust the READY line alone
	if preKill.Phase != ownership.RunningPhase || preKill.AgentPID <= 0 {
		t.Fatalf("pre-kill ownership record = %+v, want a running, agent-bound real launch", preKill)
	}
	if n := invocationCount(t, counterPath); n != 1 {
		t.Fatalf("invocation count = %d before the crash, want exactly 1 (the original's one real launch)", n)
	}
	if !procs.IsAlive(preKill.AgentPID) {
		t.Fatalf("real agent pid %d already gone before the crash: negative control failed", preKill.AgentPID)
	}
	// Genuine crash: kill outright, never Close, and only once the kill
	// is confirmed landed (Wait returned) release the agent -- a fixed
	// sleep instead would race the kill itself.
	killOrchestratorOnce()
	mustErr(t, os.WriteFile(proceedPath, nil, 0o600))
	store, err := sqlite.Open(ctx, sqlite.WithRoot(home))
	mustErr(t, err)
	defer func() { _ = store.Close() }()
	t.Setenv("ONRISE_PIPELINE_TEST_INVOCATIONS", counterPath)
	t.Setenv("ONRISE_PIPELINE_TEST_PROCEED", proceedPath2)
	// Only the replay's own probe sets these (the original already ran).
	launchDir, err := ownership.LaunchDir(home, attemptID, "0/run_agent")
	mustErr(t, err)
	probeSnapshotPath := filepath.Join(t.TempDir(), "probe-snapshot.json")
	t.Setenv("ONRISE_PIPELINE_TEST_PROBE_SNAPSHOT", probeSnapshotPath)
	t.Setenv("ONRISE_PIPELINE_TEST_RECORD_PATH", filepath.Join(launchDir, "ownership.json"))
	agent := realFencedHostAgentForTest(t, home, launcherDir)
	restarted, err := New(Options{Home: home, Store: store, Worktrees: manager, Agent: agent, GitHub: &githubSpy{}, Owner: "o", Repo: "r", BaseBranch: "main", PRTitle: "title", IssueNumber: 1})
	mustErr(t, err)
	attempt := core.Attempt{ID: core.AttemptID(attemptID), BaseCommit: base, StartedAt: time.Now().UTC()}
	eng, err := restarted.Reopen(ctx, load, "run1", attempt)
	mustErr(t, err)
	defer func() { _ = eng.Close() }()
	// Admission must authenticate the drain itself, not this test calling
	// the same channel first. Safe to retry: admission is cached.
	deadline := time.Now().Add(10 * time.Second)
	secondLaunchReleased := false
	for {
		mustErr(t, eng.Recover(ctx))
		run := getRecoveryRun(t, restarted)
		if run.State == core.RunSucceeded {
			break
		}
		// The counter reaching 2 means a second real invocation started.
		if !secondLaunchReleased && invocationCount(t, counterPath) == 2 {
			secondLaunchReleased = true
			mustErr(t, os.WriteFile(proceedPath2, nil, 0o600))
		}
		if time.Now().After(deadline) {
			t.Fatalf("run state = %q after waiting for the restarted engine to replay attempt %s, want %q", run.State, attemptID, core.RunSucceeded)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !secondLaunchReleased {
		t.Fatal("run reached RunSucceeded without this test ever observing a second real invocation start")
	}
	if n := invocationCount(t, counterPath); n != 2 {
		t.Fatalf("invocation count = %d after a succeeded replay, want exactly 2 (the crashed original plus one genuine second real run)", n)
	}
	// Production never moves a record past RunningPhase on success.
	final := readLaunchRecordForTest(t, home, attemptID)
	if final.Phase != ownership.RunningPhase || final.AgentPID <= 0 {
		t.Fatalf("final ownership record = %+v, want a running, agent-bound launch once the replay succeeded", final)
	}
	// A fresh Nonce alone is not proof: Reserve also succeeds via ENOENT
	// (coordination.go) on nothing to fence, so a regression that deleted
	// rather than fenced the original would pass this too.
	if final.Nonce == preKill.Nonce || final.HelperPID == preKill.HelperPID || final.AgentPID == preKill.AgentPID {
		t.Fatalf("final ownership record = %+v, want a genuinely distinct second launch from the original (%+v), not it reused or left untouched", final, preKill)
	}
	// The actual, independent proof: the probe copied the record it saw
	// while still running, strictly before "prepared" could unblock this
	// attempt's Reserve. Reject it missing, or any nonce/phase but Fenced.
	snapshotData, err := os.ReadFile(probeSnapshotPath) //nolint:gosec // test-owned temp path
	mustErr(t, err)
	var observed ownership.Record
	mustErr(t, json.Unmarshal(snapshotData, &observed))
	if observed.Nonce != preKill.Nonce || observed.Phase != ownership.Fenced {
		t.Fatalf("replay's own probe observed %+v before its Reserve call, want the original (%+v) already Fenced", observed, preKill)
	}
}

// runCrashingOriginalForTest is the child half above: launches the real FencedHostAgent bridge, waits for its
// own ownership record to prove the real agent genuinely active (never an elapsed-time guess), confirms the
// attempt is still genuinely incomplete, reports the attempt on stdout, then blocks until killed.
func runCrashingOriginalForTest(t *testing.T, home, claudeDir, counterPath string, stages []csfs.Stage) {
	t.Helper()
	ctx := context.Background()
	manager, err := worktree.New(filepath.Join(filepath.Dir(home), "source"), worktree.WithRoot(home))
	mustErr(t, err)
	store, err := sqlite.Open(ctx, sqlite.WithRoot(home))
	mustErr(t, err)
	load := LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: stages}}}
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
	// Deterministic barrier: the real ownership record reaching running.
	for {
		if record := tryReadLaunchRecordForTest(home, attemptID); record.Phase == ownership.RunningPhase && record.AgentPID > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("original's real managed launch never reached a running, agent-bound ownership record")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Can race the script's own first line consuming the prompt: poll too.
	for invocationCount(t, counterPath) != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("invocation count never reached 1 once the real launch was active")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Negative control: the real agent must still be genuinely mid-run.
	if _, err := os.Stat(filepath.Join(home, "worktrees", "run1", "change.txt")); !os.IsNotExist(err) { //nolint:gosec // home is the test's own fixture root
		t.Fatalf("change.txt already present (stat err=%v): the real agent must still be mid-run when interrupted", err)
	}
	_, err = fmt.Fprintf(os.Stdout, "READY %s %s\n", attemptID, base)
	mustErr(t, err)
	select {} // never returns; the parent kills this process first.
}

// TestEngineRecover_FabricatedMissingLaterStageNeverDispatches reuses the
// crash fixture with a genuine second stage: stage 0's crash is real,
// fenced via ownership's public protocol (fixture setup for the EARLIER
// step). A positive control proves admission would otherwise succeed;
// only then is stage 1 fabricated in-progress with no launch directory.
// Recover and a real Reopen->Engine.Recover must refuse, repeatedly.
func TestEngineRecover_FabricatedMissingLaterStageNeverDispatches(t *testing.T) {
	counterPath := filepath.Join(t.TempDir(), "invocations")
	proceedPath := filepath.Join(t.TempDir(), "proceed")
	stages := []csfs.Stage{{Name: "write", Prompt: "write"}, {Name: "second", Prompt: "second"}}
	if home := os.Getenv("ONRISE_PIPELINE_TEST_CRASH_HOME3"); home != "" {
		runCrashingOriginalForTest(t, home, os.Getenv("ONRISE_PIPELINE_TEST_CLAUDE_DIR"), os.Getenv("ONRISE_PIPELINE_TEST_INVOCATIONS"), stages)
		return
	}
	if runtime.GOOS == "darwin" {
		t.Skip("drain-proof full coverage is linux-only")
	}
	ctx := context.Background()
	home, _, manager := repoFixture(t)
	load := LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: stages}}}
	launcherDir := t.TempDir()
	mustErr(t, os.WriteFile(filepath.Join(launcherDir, "claude"), []byte(crashTestClaudeScript), 0o700))        //nolint:gosec // temp launcher must be executable, no credential
	cmd := exec.Command(os.Args[0], "-test.run=^TestEngineRecover_FabricatedMissingLaterStageNeverDispatches$") //nolint:gosec // this binary only, fixed selector
	cmd.Env = append(os.Environ(),
		"ONRISE_PIPELINE_TEST_CRASH_HOME3="+home, "ONRISE_PIPELINE_TEST_CLAUDE_DIR="+launcherDir,
		"ONRISE_PIPELINE_TEST_INVOCATIONS="+counterPath, "ONRISE_PIPELINE_TEST_PROCEED="+proceedPath)
	cmd.Stderr = os.Stderr
	stdout, err := cmd.StdoutPipe()
	mustErr(t, err)
	mustErr(t, cmd.Start())
	var killOrchestrator sync.Once
	killOrchestratorOnce := func() { killOrchestrator.Do(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }) }
	t.Cleanup(killOrchestratorOnce)
	// Bounded safe cleanup via StopIdentity, as the restart-path test above.
	var attemptID string
	t.Cleanup(func() {
		if attemptID == "" {
			return
		}
		record := tryReadLaunchRecordForTest(home, attemptID)
		if record.HelperPID <= 0 {
			return
		}
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = procs.StopIdentity(stopCtx, procs.Identity{PID: record.HelperPID, StartTime: record.HelperStart, GroupID: record.HelperPID}, procs.StopOptions{})
	})
	ready := make(chan string, 1)
	go func() { line, _ := bufio.NewReader(stdout).ReadString('\n'); ready <- line }()
	var base string
	select {
	case line := <-ready:
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[0] != "READY" {
			t.Fatalf("original process startup: %q", line)
		}
		attemptID, base = fields[1], fields[2]
	case <-time.After(10 * time.Second):
		t.Fatal("original process did not report readiness")
	}
	preKill := readLaunchRecordForTest(t, home, attemptID)
	if preKill.Phase != ownership.RunningPhase || preKill.AgentPID <= 0 {
		t.Fatalf("pre-kill ownership record = %+v, want a running, agent-bound real launch", preKill)
	}
	killOrchestratorOnce()
	mustErr(t, os.WriteFile(proceedPath, nil, 0o600))

	// Fixture setup for stage 0 (the EARLIER step, not the one under test).
	dir0, err := ownership.LaunchDir(home, attemptID, "0/run_agent")
	mustErr(t, err)
	fenceDeadline := time.Now().Add(10 * time.Second)
	for {
		decision, _ := procs.VerifyLaunchReplaySafe(ctx, dir0)
		if decision == ownership.FencedDecision {
			break
		}
		if time.Now().After(fenceDeadline) {
			t.Fatal("stage 0's real crashed launch was never verified drained")
		}
		time.Sleep(10 * time.Millisecond)
	}

	store, err := sqlite.Open(ctx, sqlite.WithRoot(home))
	mustErr(t, err)
	defer func() { _ = store.Close() }()
	// Unrelated run, present throughout (CreateRun only accepts RunQueued).
	mustErr(t, store.WithTx(ctx, func(tx core.StoreTx) error {
		return tx.CreateRun(ctx, core.Run{ID: "bystander", Factory: "demo", State: core.RunQueued, CreatedAt: time.Now(), Version: 1})
	}))
	bystanderRun := func() (run core.Run) {
		mustErr(t, store.WithTx(ctx, func(tx core.StoreTx) error {
			var err error
			run, err = tx.GetRun(ctx, "bystander")
			return err
		}))
		return run
	}
	bystanderBefore := bystanderRun()

	p, err := New(Options{Home: home, Store: store, Worktrees: manager, Agent: realFencedHostAgentForTest(t, home, launcherDir), GitHub: &githubSpy{}, Owner: "o", Repo: "r", BaseBranch: "main", PRTitle: "title", IssueNumber: 1})
	mustErr(t, err)
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy

	// Positive control: stage 0 alone, truthfully marked, resets.
	mustErr(t, p.Recover(ctx, load, "run1"))
	if spy.resets != 1 {
		t.Fatalf("resets = %d, want 1 (stage 0's genuinely fenced launch must reset cleanly before any fabrication)", spy.resets)
	}
	positiveRecord, err := readStep(home, "run1", attemptID)
	mustErr(t, err)
	if positiveRecord.Status != stepResetDone {
		t.Fatalf("record = %+v, want %q (stage 0's own prefix must be eligible for replay on its own)", positiveRecord, stepResetDone)
	}

	// Fabricate the missing later launch evidence in isolated test data.
	mustErr(t, writeStep(home, "run1", attemptID, interruptedStep{Stage: "second", StageIndexKnown: true, StageIndex: 1, Kind: core.StepRunAgent, Status: stepInProgress}))

	mustErr(t, p.Recover(ctx, load, "run1"))
	if spy.resets != 1 {
		t.Fatalf("resets = %d, want still 1 (the fabricated later-stage marker must never be reset or replayed)", spy.resets)
	}
	fabricatedRecord, err := readStep(home, "run1", attemptID)
	mustErr(t, err)
	if fabricatedRecord.Status != stepInProgress || fabricatedRecord.Stage != "second" {
		t.Fatalf("record = %+v, want the fabricated marker preserved untouched", fabricatedRecord)
	}
	run := getRecoveryRun(t, p)
	if run.State != core.RunNeedsReconcile {
		t.Fatalf("run state = %q, want %q", run.State, core.RunNeedsReconcile)
	}

	// Engine.Recover via Reopen must also refuse, repeatedly.
	t.Setenv("ONRISE_PIPELINE_TEST_INVOCATIONS", counterPath)
	t.Setenv("ONRISE_PIPELINE_TEST_PROCEED", proceedPath)
	attempt := core.Attempt{ID: core.AttemptID(attemptID), BaseCommit: base, StartedAt: time.Now().UTC()}
	eng, err := p.Reopen(ctx, load, "run1", attempt)
	mustErr(t, err)
	defer func() { _ = eng.Close() }()
	for i := 0; i < 5; i++ {
		mustErr(t, eng.Recover(ctx))
	}
	if n := invocationCount(t, counterPath); n != 1 {
		t.Fatalf("invocation count = %d after repeated Engine.Recover calls, want exactly 1 (no replay ever dispatched for the fabricated stage)", n)
	}
	runAfter := getRecoveryRun(t, p)
	if runAfter.State != core.RunNeedsReconcile {
		t.Fatalf("run state = %q after Engine.Recover, want %q", runAfter.State, core.RunNeedsReconcile)
	}
	afterRecord, err := readStep(home, "run1", attemptID)
	mustErr(t, err)
	if afterRecord.Status != stepInProgress || afterRecord.Stage != "second" {
		t.Fatalf("record = %+v after Engine.Recover, want the fabricated marker still untouched", afterRecord)
	}
	if bystanderAfter := bystanderRun(); bystanderAfter != bystanderBefore {
		t.Fatalf("bystander run = %+v, want unchanged %+v", bystanderAfter, bystanderBefore)
	}
}

// recoverManagedFixture builds a managed Pipeline with run1/attempt1
// recorded and a trivially-fenceable (Reserved) stage-0 directory --
// shared setup needing no real helper process.
func recoverManagedFixture(t *testing.T) (*Pipeline, string, *countingWorktrees) {
	t.Helper()
	ctx := context.Background()
	home, _, manager := repoFixture(t)
	store, err := sqlite.Open(ctx, sqlite.WithRoot(home))
	mustErr(t, err)
	t.Cleanup(func() { _ = store.Close() })
	blobs, err := blobfs.New(blobfs.WithRoot(home))
	mustErr(t, err)
	t.Cleanup(func() { _ = blobs.Close() })
	p, err := New(Options{Home: home, Store: store, Worktrees: manager, Agent: newSelectedHostAgent(t, home, blobs), GitHub: &githubSpy{}, Owner: "o", Repo: "r", BaseBranch: "main", PRTitle: "title", IssueNumber: 1})
	mustErr(t, err)
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy
	base := gitTest(t, filepath.Join(home, "worktrees", "run1"), "rev-parse", "HEAD")
	mustErr(t, store.WithTx(ctx, func(tx core.StoreTx) error {
		if err := tx.CreateRun(ctx, core.Run{ID: "run1", Factory: "demo", State: core.RunQueued, CreatedAt: time.Now(), Version: 1}); err != nil {
			return err
		}
		if err := tx.RecordAttemptIntent(ctx, "run1", core.Attempt{ID: "attempt1", BaseCommit: base, StartedAt: time.Now()}); err != nil {
			return err
		}
		return tx.UpdateRunState(ctx, "run1", 1, core.RunRunning)
	}))
	dir, err := ownership.LaunchDir(home, "attempt1", "0/run_agent")
	mustErr(t, err)
	mustErr(t, ownership.EnsureDir(home, dir))
	helper := deadProcess(t)
	mustErr(t, ownership.Reserve(ctx, dir, ownership.Record{Attempt: filepath.Base(dir), Generation: 7, Nonce: "n", HelperPID: helper.PID, HelperStart: helper.StartTime}))
	return p, home, spy
}

// TestRecover_ReorderedStageNeverReusesAnEarlierProvenDirectory proves the
// attack a by-name lookup would allow: the reordered factory puts "beta"
// (really stage 1, never launched) at index 0, where stage 0's own
// already-fenceable directory lives under its real name "alpha".
func TestRecover_ReorderedStageNeverReusesAnEarlierProvenDirectory(t *testing.T) {
	ctx := context.Background()
	p, home, spy := recoverManagedFixture(t)
	mustErr(t, writeStep(home, "run1", "attempt1", interruptedStep{Stage: "beta", StageIndexKnown: true, StageIndex: 1, Kind: core.StepRunAgent, Status: stepInProgress}))
	load := LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "beta", Prompt: "beta"}, {Name: "alpha", Prompt: "alpha"}}}}}
	mustErr(t, p.Recover(ctx, load, "run1"))
	if spy.resets != 0 {
		t.Fatalf("resets = %d, want 0 (a reordered factory must never let an earlier, differently-named stage's directory prove this marker's own missing launch)", spy.resets)
	}
	record, err := readStep(home, "run1", "attempt1")
	mustErr(t, err)
	if record.Status != stepInProgress || record.Stage != "beta" {
		t.Fatalf("record = %+v, want the marker preserved untouched", record)
	}
	if run := getRecoveryRun(t, p); run.State != core.RunNeedsReconcile {
		t.Fatalf("run state = %q, want %q", run.State, core.RunNeedsReconcile)
	}
}

// TestRecover_LegacyMarkerStageIndexAmbiguity proves a legacy marker's
// zero-value StageIndex is unsafe once a second stage exists, but
// harmless on a single-stage factory with no other index to confuse it.
func TestRecover_LegacyMarkerStageIndexAmbiguity(t *testing.T) {
	ctx := context.Background()
	assertResets := func(stages []csfs.Stage, want int) {
		p, home, spy := recoverManagedFixture(t)
		mustErr(t, writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, Status: stepInProgress}))
		mustErr(t, p.Recover(ctx, LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: stages}}}, "run1"))
		if spy.resets != want {
			t.Fatalf("resets = %d, want %d", spy.resets, want)
		}
	}
	assertResets([]csfs.Stage{{Name: "write", Prompt: "write"}}, 1)
	assertResets([]csfs.Stage{{Name: "write", Prompt: "write"}, {Name: "second", Prompt: "second"}}, 0)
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
