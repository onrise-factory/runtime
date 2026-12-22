package pipeline

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/procs"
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

// TestRecover_VerifiedDeadLeaderSpawnNeverSucceeded_AllowsReset proves
// blocker #2/#3's narrowed safe-replay case: a managed launch whose
// recorded helper is independently confirmed dead, and whose record
// proves no agent was ever actually spawned (AgentPID still zero), is
// replay-safe -- the interrupted step resets exactly as the legacy
// StepReplaySafe path always did.
func TestRecover_VerifiedDeadLeaderSpawnNeverSucceeded_AllowsReset(t *testing.T) {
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
	if spy.resets != 1 {
		t.Fatalf("resets = %d, want 1 (dead leader, no agent ever spawned, must allow replay)", spy.resets)
	}
	record, err := readStep(home, "run1", "attempt1")
	if err != nil || record.Status != stepResetDone {
		t.Fatalf("record=%+v err=%v", record, err)
	}
}

// TestRecover_VerifiedDeadLeaderWithRecordedAgent_NeverResetsAndParksNeedsReconcile
// proves blocker #2's fix: a managed launch whose recorded helper is
// confirmed dead but whose record proves an agent WAS spawned must never
// be treated as safe to replay, and must never be signalled, because
// Record carries no durable start time for the agent itself -- any
// identity built from a fresh lookup at that PID would describe
// whichever process currently occupies it, not provably the original
// agent. The attempt stays parked at needs_reconcile and the still-alive
// process is left completely untouched.
func TestRecover_VerifiedDeadLeaderWithRecordedAgent_NeverResetsAndParksNeedsReconcile(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy

	helper := deadProcess(t)
	agent := exec.Command("sleep", "30") //nolint:gosec // fixed test command
	agentHandle, err := procs.Start(agent)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = agentHandle.Stop(context.Background(), procs.StopOptions{}) })
	reserveAndLaunch(t, home, "attempt1", "0/run_agent", helper, agentHandle.Identity().PID)

	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, Status: stepInProgress}); err != nil {
		t.Fatal(err)
	}
	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 0 {
		t.Fatalf("resets = %d, want 0 (a recorded agent, unverifiable, must never be replayed)", spy.resets)
	}
	if !procs.IsAlive(agentHandle.Identity().PID) {
		t.Fatal("agent process was signalled despite having no verifiable original identity")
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
