package pipeline

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	blobfs "github.com/onrise-factory/runtime/internal/blob/fs"
	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/procs"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

// deadProcess starts and immediately stops a real process, so its PID is
// (overwhelmingly likely to be) unassigned by the time the caller uses
// it as a durable "verified dead" identity.
func deadProcess(t *testing.T) procs.Identity {
	t.Helper()
	cmd := exec.Command("sleep", "30") //nolint:gosec // fixed test command
	handle, err := procs.Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	id := handle.Identity()
	if err := handle.Stop(context.Background(), procs.StopOptions{}); err != nil {
		t.Fatal(err)
	}
	_, _ = handle.Wait()
	return id
}

// reserveAndLaunch drives attemptID/stepID's real ownership protocol to
// RunningPhase under a caller-chosen helper identity and agent pid,
// standing in for the real fenced host launch this package's own
// compositeExecutor would otherwise have driven.
func reserveAndLaunch(t *testing.T, home, attemptID, stepID string, helper procs.Identity, agentPID int) string {
	t.Helper()
	dir, err := ownership.LaunchDir(home, attemptID, stepID)
	if err != nil {
		t.Fatal(err)
	}
	if err := ownership.EnsureDir(home, dir); err != nil {
		t.Fatal(err)
	}
	// Record.Attempt is validated against the launch directory's own
	// basename (the LaunchID ownership.LaunchDir derived), matching
	// host.go's own deriveFencedLaunch convention -- never the engine's
	// attempt id directly.
	record := ownership.Record{Attempt: filepath.Base(dir), Generation: 7, Nonce: "n", HelperPID: helper.PID, HelperStart: helper.StartTime}
	if err := ownership.Reserve(context.Background(), dir, record); err != nil {
		t.Fatal(err)
	}
	if err := ownership.Launch(context.Background(), dir, record, func() (int, error) { return agentPID, nil }); err != nil {
		t.Fatal(err)
	}
	return dir
}

// reserveAndFailSpawn durably records a launch that crossed into
// ownership.Launching under helper, but whose spawn never actually
// produced a process (standing in for a real exec failure): the record
// is left at Phase Launching with AgentPID still zero, never reaching
// RunningPhase.
func reserveAndFailSpawn(t *testing.T, home, attemptID, stepID string, helper procs.Identity) string {
	t.Helper()
	dir, err := ownership.LaunchDir(home, attemptID, stepID)
	if err != nil {
		t.Fatal(err)
	}
	if err := ownership.EnsureDir(home, dir); err != nil {
		t.Fatal(err)
	}
	record := ownership.Record{Attempt: filepath.Base(dir), Generation: 7, Nonce: "n", HelperPID: helper.PID, HelperStart: helper.StartTime}
	if err := ownership.Reserve(context.Background(), dir, record); err != nil {
		t.Fatal(err)
	}
	if err := ownership.Launch(context.Background(), dir, record, func() (int, error) { return 0, errors.New("spawn failed") }); err == nil {
		t.Fatal("ownership.Launch: want spawn error, got nil")
	}
	return dir
}

// TestRecover_ReservedNeverLaunched_AllowsReset proves the one safe
// replay case this package keeps: a launch reserved but never handed to
// ownership.Launch -- its record never crossed authorization, so
// ownership.Recover fences it on the spot (Decision FencedDecision) --
// resets exactly as the legacy StepReplaySafe path always did.
func TestRecover_ReservedNeverLaunched_AllowsReset(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy

	dir, err := ownership.LaunchDir(home, "attempt1", "0/run_agent")
	if err != nil {
		t.Fatal(err)
	}
	if err := ownership.EnsureDir(home, dir); err != nil {
		t.Fatal(err)
	}
	helper := deadProcess(t)
	record := ownership.Record{Attempt: filepath.Base(dir), Generation: 7, Nonce: "n", HelperPID: helper.PID, HelperStart: helper.StartTime}
	if err := ownership.Reserve(context.Background(), dir, record); err != nil {
		t.Fatal(err)
	}

	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 1 {
		t.Fatalf("resets = %d, want 1 (reserved but never launched, never crossed authorization, must allow replay)", spy.resets)
	}
	stepRecord, err := readStep(home, "run1", "attempt1")
	if err != nil || stepRecord.Status != stepResetDone {
		t.Fatalf("record=%+v err=%v", stepRecord, err)
	}
}

// TestRecover_CrossedAuthorizationWithNoAgentRecorded_NeverResetsAndParksNeedsReconcile
// proves this package's narrowed safety boundary: once a launch's record
// crosses authorization (Phase Launching or later), it is never safe to
// replay even when AgentPID is still zero and the recorded helper is
// independently confirmed dead -- a crash between the spawn callback
// returning a PID and that PID being durably written can leave a live
// agent this package has no provable identity for. The attempt stays
// parked at needs_reconcile and nothing is signalled.
func TestRecover_CrossedAuthorizationWithNoAgentRecorded_NeverResetsAndParksNeedsReconcile(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy

	helper := deadProcess(t)
	reserveAndFailSpawn(t, home, "attempt1", "0/run_agent", helper)

	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 0 {
		t.Fatalf("resets = %d, want 0 (crossed authorization, no provable agent identity, must never be replayed)", spy.resets)
	}
	run := getRecoveryRun(t, p)
	stepRecord, err := readStep(home, "run1", "attempt1")
	if err != nil {
		t.Fatal(err)
	}
	if run.State != core.RunNeedsReconcile || stepRecord.Status != stepNeedsReconcile {
		t.Fatalf("run=%+v record=%+v", run, stepRecord)
	}
}

// TestRecover_LiveLeader_NeverResetsAndParksNeedsReconcile proves the
// other half: a managed launch whose recorded helper is still alive must
// never be reset or replayed -- it is protected -- and the run is parked
// at needs_reconcile with no signal sent to the live process.
func TestRecover_LiveLeader_NeverResetsAndParksNeedsReconcile(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy

	live := exec.Command("sleep", "30") //nolint:gosec // fixed test command
	helperHandle, err := procs.Start(live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = helperHandle.Stop(context.Background(), procs.StopOptions{}) })
	reserveAndLaunch(t, home, "attempt1", "0/run_agent", helperHandle.Identity(), deadProcess(t).PID)

	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 0 {
		t.Fatalf("resets = %d, want 0 (live leader must never be reset or replayed)", spy.resets)
	}
	if !procs.IsAlive(helperHandle.Identity().PID) {
		t.Fatal("live leader was signalled despite being protected")
	}
	run := getRecoveryRun(t, p)
	record, err := readStep(home, "run1", "attempt1")
	if err != nil {
		t.Fatal(err)
	}
	if run.State != core.RunNeedsReconcile || record.Status != stepNeedsReconcile {
		t.Fatalf("run=%+v record=%+v", run, record)
	}
}

// TestRecover_MissingLatestManagedLaunchNeverResetsAndParksNeedsReconcile
// proves the gap a stage's eventual git commit can never catch:
// writeStep (executor.go) durably marks a RunAgent step in_progress
// before that step's real fenced launch ever runs, so a crash in
// exactly that gap -- before ownership.Reserve -- leaves no launch
// directory at all for a managed attempt's latest reached stage.
// Recover must deny replay, never treat that missing directory as an
// unreached, safe-to-replay one.
func TestRecover_MissingLatestManagedLaunchNeverResetsAndParksNeedsReconcile(t *testing.T) {
	ctx := context.Background()
	home, _, manager := repoFixture(t)
	store, err := sqlite.Open(ctx, sqlite.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	blobs, err := blobfs.New(blobfs.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blobs.Close() }()
	p, err := New(Options{Home: home, Store: store, Worktrees: manager, Agent: newSelectedHostAgent(t, home, blobs), GitHub: &githubSpy{}, Owner: "o", Repo: "r", BaseBranch: "main", PRTitle: "title", IssueNumber: 1})
	if err != nil {
		t.Fatal(err)
	}
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy
	base := gitTest(t, filepath.Join(home, "worktrees", "run1"), "rev-parse", "HEAD")
	if err := store.WithTx(ctx, func(tx core.StoreTx) error {
		if err := tx.CreateRun(ctx, core.Run{ID: "run1", Factory: "demo", State: core.RunQueued, CreatedAt: time.Now(), Version: 1}); err != nil {
			return err
		}
		if err := tx.RecordAttemptIntent(ctx, "run1", core.Attempt{ID: "attempt1", BaseCommit: base, StartedAt: time.Now()}); err != nil {
			return err
		}
		return tx.UpdateRunState(ctx, "run1", 1, core.RunRunning)
	}); err != nil {
		t.Fatal(err)
	}

	// No ownership.Reserve ever ran for "write"/RunAgent: the exact
	// crash gap between writeStep and the real fenced launch.
	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	load := LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "write", Prompt: "write"}}}}}
	if err := p.Recover(ctx, load, "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 0 {
		t.Fatalf("resets = %d, want 0 (an in_progress RunAgent step with no launch evidence at all must never be replayed)", spy.resets)
	}
	run := getRecoveryRun(t, p)
	record, err := readStep(home, "run1", "attempt1")
	if err != nil {
		t.Fatal(err)
	}
	if run.State != core.RunNeedsReconcile || record.Status != stepNeedsReconcile {
		t.Fatalf("run=%+v record=%+v", run, record)
	}
}
