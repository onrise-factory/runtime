package pipeline

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/procs"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
	"github.com/onrise-factory/runtime/internal/worktree"
)

func recoveryFixture(t *testing.T, state core.RunState, attempts ...string) (*Pipeline, string, *worktree.Manager) {
	t.Helper()
	ctx := context.Background()
	home, _, manager := repoFixture(t)
	store, err := sqlite.Open(ctx, sqlite.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	base := gitTest(t, filepath.Join(home, "worktrees", "run1"), "rev-parse", "HEAD")
	err = store.WithTx(ctx, func(tx core.StoreTx) error {
		if err := tx.CreateRun(ctx, core.Run{ID: "run1", Factory: "demo", State: core.RunQueued, CreatedAt: time.Now(), Version: 1}); err != nil {
			return err
		}
		for _, id := range attempts {
			if err := tx.RecordAttemptIntent(ctx, "run1", core.Attempt{ID: core.AttemptID(id), BaseCommit: base, StartedAt: time.Now()}); err != nil {
				return err
			}
		}
		if state == core.RunQueued {
			return nil
		}
		if err := tx.UpdateRunState(ctx, "run1", 1, core.RunRunning); err != nil {
			return err
		}
		if state == core.RunRunning {
			return nil
		}
		return tx.UpdateRunState(ctx, "run1", 2, state)
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := New(Options{Home: home, Store: store, Worktrees: manager, Agent: &editingAgent{}, GitHub: &githubSpy{}, Owner: "o", Repo: "r", BaseBranch: "main", PRTitle: "title", IssueNumber: 1})
	if err != nil {
		t.Fatal(err)
	}
	return p, home, manager
}
func recordIdentity(t *testing.T, home, attempt string, ids ...procs.Identity) {
	t.Helper()
	path, err := attemptFile(home, "run1", attempt, identitiesFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := procs.SaveIdentities(&buf, ids); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}
func liveProcess(t *testing.T) procs.Identity {
	t.Helper()
	cmd := exec.Command("sleep", "30") //nolint:gosec // fixed test command
	handle, err := procs.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = handle.Stop(context.Background(), procs.StopOptions{}) })
	go func() { _, _ = handle.Wait() }()
	return handle.Identity()
}
func TestRecover_StopsMatchingIdentitiesAcrossAttempts(t *testing.T) {
	p, home, _ := recoveryFixture(t, core.RunRunning, "attempt1", "attempt2")
	first, second, untouched := liveProcess(t), liveProcess(t), liveProcess(t)
	recordIdentity(t, home, "attempt1", first)
	mismatched := untouched
	mismatched.StartTime++
	recordIdentity(t, home, "attempt2", second, mismatched)
	if err := p.Recover(context.Background(), LoadResult{}, "run1"); err != nil {
		t.Fatal(err)
	}
	if procs.IsAlive(first.PID) || procs.IsAlive(second.PID) {
		t.Fatal("recorded processes survived")
	}
	if !procs.IsAlive(untouched.PID) {
		t.Fatal("mismatched identity was stopped")
	}
	for _, id := range []string{"attempt1", "attempt2"} {
		path, _ := attemptFile(home, "run1", id, identitiesFile)
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("identity file %s remains: %v", id, err)
		}
	}
}
func TestRecover_NoStepRecordIsNoOp(t *testing.T) {
	p, home, _ := recoveryFixture(t, core.RunRunning, "attempt1")
	dir := filepath.Join(home, "worktrees", "run1")
	if err := os.WriteFile(filepath.Join(dir, "untracked"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.Recover(context.Background(), LoadResult{}, "run1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "untracked")); err != nil {
		t.Fatal(err)
	}
	var run core.Run
	_ = p.options.Store.WithTx(context.Background(), func(tx core.StoreTx) error {
		var err error
		run, err = tx.GetRun(context.Background(), "run1")
		return err
	})
	if run.State != core.RunRunning {
		t.Fatalf("state = %s", run.State)
	}
}
// recoveryLoad's Factory carries the single stage ("write") every
// fixture's writeStep already records, so Recover's own Stage->index
// lookup (the real recorded active-step identity) resolves to the same
// "0/run_agent" launch ID these tests' ownership fixtures already use.
func recoveryLoad() LoadResult {
	return LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "write"}}}}}
}

// multiStageRecoveryLoad adds a second stage ("review") after "write",
// standing in for a multi-agent pipeline whose final stage is a second,
// distinct StepRunAgent launch.
func multiStageRecoveryLoad() LoadResult {
	return LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "write"}, {Name: "review"}}}}}
}

var _ = reflect.DeepEqual

type countingWorktrees struct {
	*worktree.Manager
	resets   int
	failOnce bool
}

func (w *countingWorktrees) Reset(ctx context.Context, runID string) error {
	w.resets++
	if w.failOnce {
		w.failOnce = false
		return errors.New("reset unavailable")
	}
	return w.Manager.Reset(ctx, runID)
}
// TestRecover_ReplaySafeResetsToBaseOnce proves both the unchanged
// legacy-only reset (no ownership evidence at all, first call) and the
// idempotent revisit of an already reset_done step: the second call
// never resets a second time, but still revalidates ownership and still
// runs the legacy sweep -- it no longer short-circuits before either,
// the way a bare "already reset_done" check once did.
func TestRecover_ReplaySafeResetsToBaseOnce(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy
	dir := filepath.Join(home, "worktrees", "run1")
	base := gitTest(t, dir, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(dir, "stray"), []byte("dirty"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if p.options.Agent.(*editingAgent).calls != 0 {
		t.Fatal("recovery called agent")
	}
	if spy.resets != 1 || gitTest(t, dir, "rev-parse", "HEAD") != base {
		t.Fatalf("resets=%d, HEAD differs", spy.resets)
	}
	if _, err := os.Stat(filepath.Join(dir, "stray")); !os.IsNotExist(err) {
		t.Fatalf("dirty file remains: %v", err)
	}
	recordIdentity(t, home, "attempt1", procs.Identity{PID: 999999, StartTime: 1, GroupID: 999999})
	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	path, _ := attemptFile(home, "run1", "attempt1", identitiesFile)
	if spy.resets != 1 {
		t.Fatalf("second reset: %d", spy.resets)
	}
	stepRecord, err := readStep(home, "run1", "attempt1")
	if err != nil || stepRecord.Status != stepResetDone {
		t.Fatalf("revisit changed the already-settled step: record=%+v err=%v", stepRecord, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("revisiting an already reset_done step must still sweep the legacy survivor recorded afterward: %v", err)
	}
}

func humanRecoveryFixture(t *testing.T, state core.RunState) (*Pipeline, string, *countingWorktrees) {
	t.Helper()
	p, home, manager := recoveryFixture(t, state, "attempt1")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy
	p.options.StepLabel = func(k core.StepKind) (core.StepLabel, bool) {
		if k == core.StepRunAgent {
			return core.StepRequiresHuman, true
		}
		return k.Label()
	}
	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	return p, home, spy
}
func getRecoveryRun(t *testing.T, p *Pipeline) core.Run {
	t.Helper()
	var run core.Run
	err := p.options.Store.WithTx(context.Background(), func(tx core.StoreTx) error {
		var err error
		run, err = tx.GetRun(context.Background(), "run1")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return run
}
func TestRecover_RequiresHumanPersistsReasonAndFiles(t *testing.T) {
	p, home, spy := humanRecoveryFixture(t, core.RunRunning)
	dir := filepath.Join(home, "worktrees", "run1")
	if err := os.WriteFile(filepath.Join(dir, "tracked"), []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, dir, "add", "tracked")
	gitTest(t, dir, "commit", "-m", "tracked")
	if err := os.WriteFile(filepath.Join(dir, "tracked"), []byte("two"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "untracked"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	status, err := spy.Status(context.Background(), "run1")
	if err != nil {
		t.Fatal(err)
	}
	head := gitTest(t, dir, "rev-parse", "HEAD")
	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	record, err := readStep(home, "run1", "attempt1")
	if err != nil {
		t.Fatal(err)
	}
	if p.options.Agent.(*editingAgent).calls != 0 {
		t.Fatal("recovery called agent")
	}
	if getRecoveryRun(t, p).State != core.RunNeedsReconcile || record.Status != stepNeedsReconcile || record.Reason != "worktree changed by interrupted attempt attempt1" || !reflect.DeepEqual(record.Changed, status.Changed) || !reflect.DeepEqual(record.Untracked, status.Untracked) || spy.resets != 0 || gitTest(t, dir, "rev-parse", "HEAD") != head {
		t.Fatalf("record=%+v, status=%+v, resets=%d", record, status, spy.resets)
	}
}
func TestRecover_RequiresHumanSecondCallIsNoOp(t *testing.T) {
	p, home, spy := humanRecoveryFixture(t, core.RunRunning)
	for range 2 {
		if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
			t.Fatal(err)
		}
	}
	record, err := readStep(home, "run1", "attempt1")
	if err != nil {
		t.Fatal(err)
	}
	run := getRecoveryRun(t, p)
	if p.options.Agent.(*editingAgent).calls != 0 {
		t.Fatal("recovery called agent")
	}
	if run.State != core.RunNeedsReconcile || run.Version != 3 || spy.resets != 0 || record.Status != stepNeedsReconcile {
		t.Fatalf("run=%+v record=%+v resets=%d", run, record, spy.resets)
	}
}
func TestRecover_QueuedRunWithStepRecordReachesDecision(t *testing.T) {
	p, _, _ := humanRecoveryFixture(t, core.RunQueued)
	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	run := getRecoveryRun(t, p)
	if run.State != core.RunNeedsReconcile || run.Version != 3 {
		t.Fatalf("run=%+v", run)
	}
}
func TestRecover_BlockedRunIsSweptNotReset(t *testing.T) {
	p, home, spy := humanRecoveryFixture(t, core.RunBlocked)
	id := liveProcess(t)
	recordIdentity(t, home, "attempt1", id)
	head := gitTest(t, filepath.Join(home, "worktrees", "run1"), "rev-parse", "HEAD")
	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if procs.IsAlive(id.PID) || spy.resets != 0 || getRecoveryRun(t, p).State != core.RunBlocked || gitTest(t, filepath.Join(home, "worktrees", "run1"), "rev-parse", "HEAD") != head {
		t.Fatal("blocked run changed or process survived")
	}
}

func TestRecover_ResetFailureCanRetry(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1")
	spy := &countingWorktrees{Manager: manager, failOnce: true}
	p.options.Worktrees = spy
	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err == nil {
		t.Fatal("reset failure was ignored")
	}
	record, err := readStep(home, "run1", "attempt1")
	if err != nil || record.Status != stepInProgress {
		t.Fatalf("record=%+v err=%v", record, err)
	}
	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	record, err = readStep(home, "run1", "attempt1")
	if err != nil || record.Status != stepResetDone || spy.resets != 2 {
		t.Fatalf("record=%+v err=%v resets=%d", record, err, spy.resets)
	}
}
