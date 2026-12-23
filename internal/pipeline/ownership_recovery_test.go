package pipeline

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/procs"
)

func fileExists(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Stat(path)
	if err == nil {
		return true
	}
	if os.IsNotExist(err) {
		return false
	}
	t.Fatal(err)
	return false
}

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

	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, Status: stepInProgress, LaunchID: "0/run_agent"}); err != nil {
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

	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, Status: stepInProgress, LaunchID: "0/run_agent"}); err != nil {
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

	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, Status: stepInProgress, LaunchID: "0/run_agent"}); err != nil {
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

// TestRecover_CrossedAuthorizationWithVerifiedDrainProof_AllowsReset proves
// this package's Factory #100 activation: a managed launch whose record
// crossed authorization is no longer parked at needs_reconcile forever once
// its agent genuinely exited. reconcileLaunch now escalates through
// procs.VerifyLaunchReplaySafe -- the same function internal/engine.Engine.Recover
// uses, never a locally reimplemented decision -- to a real kernel-verified
// drain-proof query (ownership.FenceDrained via internal/drainpeer) against
// the exact helper this launch's own record names. Only once that live
// reply confirms the agent drained does this test expect a reset.
func TestRecover_CrossedAuthorizationWithVerifiedDrainProof_AllowsReset(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("DrainProofDrained (full coverage) is Linux-only; see internal/procs's own Darwin-pinned sibling test")
	}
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

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	permit := ownership.Record{Attempt: filepath.Base(dir), Generation: 7, Nonce: "drain-proof-nonce"}
	// Blocks on stdin instead of exiting immediately, so this test
	// controls exactly when the agent goes away (mirrors
	// internal/engine's own TestRecover_ManagedAttemptLaunchedAndRunning_DrainProofProvesSafeReplay).
	agent := exec.Command("/bin/sh", "-c", "cat >/dev/null")
	probe, err := exec.LookPath("true")
	if err != nil {
		t.Fatal(err)
	}
	handle, err := procs.LaunchFenced(ctx, exec.Command(probe), agent, dir, permit) //nolint:gosec // test-only: probe resolved via LookPath
	if err != nil {
		t.Fatalf("procs.LaunchFenced: %v", err)
	}
	t.Cleanup(handle.Close)
	if _, err := handle.ResolveStartup(ctx); err != nil {
		t.Fatalf("ResolveStartup: %v", err)
	}
	if err := handle.Stdin.Close(); err != nil {
		t.Fatalf("close agent stdin: %v", err)
	}
	if _, err := handle.Wait(ctx); err != nil {
		t.Fatalf("Wait: %v", err)
	}

	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, Status: stepInProgress, LaunchID: "0/run_agent"}); err != nil {
		t.Fatal(err)
	}
	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 1 {
		t.Fatalf("resets = %d, want 1 (real kernel-verified drain proof independently proved safe replay)", spy.resets)
	}
	stepRecord, err := readStep(home, "run1", "attempt1")
	if err != nil || stepRecord.Status != stepResetDone {
		t.Fatalf("record=%+v err=%v", stepRecord, err)
	}
}

// TestRecover_EarlierAttemptUnsafeEvidence_BlocksLaterAttemptReplay proves
// the ordering this package's doc comments require: every attempt's own
// durable ownership evidence is inspected before any reset or replay, not
// only the current attempt's -- an earlier attempt's own still-unresolved
// crossed-authorization launch blocks the later, current attempt's replay
// exactly as the current attempt's own unresolved evidence would.
func TestRecover_EarlierAttemptUnsafeEvidence_BlocksLaterAttemptReplay(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1", "attempt2")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy

	helper := deadProcess(t)
	reserveAndFailSpawn(t, home, "attempt1", "0/run_agent", helper)

	if err := writeStep(home, "run1", "attempt2", interruptedStep{Stage: "write", Kind: core.StepRunAgent, Status: stepInProgress, LaunchID: "0/run_agent"}); err != nil {
		t.Fatal(err)
	}
	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 0 {
		t.Fatalf("resets = %d, want 0 (an earlier attempt's own unresolved launch evidence must block a later attempt's replay)", spy.resets)
	}
	run := getRecoveryRun(t, p)
	stepRecord, err := readStep(home, "run1", "attempt2")
	if err != nil {
		t.Fatal(err)
	}
	if run.State != core.RunNeedsReconcile || stepRecord.Status != stepNeedsReconcile {
		t.Fatalf("run=%+v record=%+v", run, stepRecord)
	}
}

// TestRecover_MixedLegacyIdentityAndUnsafeManagedAttempt_SweepsLegacyButNeverResetsOrSignals
// proves the legacy identities.json survivor sweep is gated per attempt,
// not for the run as a whole: attempt1's own recorded identity is still
// swept (its own evidence is independently safe -- it has none), but
// nothing recorded for attempt2 is ever touched while attempt2's own
// managed evidence remains unresolved, including a second, legacy-style
// identity recorded within attempt2 itself (standing in for an attempt
// that used both mechanisms) -- proving the gate is attempt2's own
// unresolved ownership evidence, not merely "this run has a managed
// attempt in it" generally, and that it is never masked by attempt1's
// unrelated, independently-safe sweep.
func TestRecover_MixedLegacyIdentityAndUnsafeManagedAttempt_SweepsLegacyButNeverResetsOrSignals(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1", "attempt2")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy

	legacy := liveProcess(t)
	recordIdentity(t, home, "attempt1", legacy)

	live := exec.Command("sleep", "30") //nolint:gosec // fixed test command
	helperHandle, err := procs.Start(live)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = helperHandle.Stop(context.Background(), procs.StopOptions{}) })
	reserveAndLaunch(t, home, "attempt2", "0/run_agent", helperHandle.Identity(), deadProcess(t).PID)

	legacyWithinManaged := liveProcess(t)
	recordIdentity(t, home, "attempt2", legacyWithinManaged)

	if err := writeStep(home, "run1", "attempt2", interruptedStep{Stage: "write", Kind: core.StepRunAgent, Status: stepInProgress, LaunchID: "0/run_agent"}); err != nil {
		t.Fatal(err)
	}
	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if procs.IsAlive(legacy.PID) {
		t.Fatal("attempt1's own legacy identity survivor was not swept despite being independently safe")
	}
	if path, _ := attemptFile(home, "run1", "attempt1", identitiesFile); fileExists(t, path) {
		t.Fatal("attempt1's identities file was not removed after sweeping")
	}
	if !procs.IsAlive(helperHandle.Identity().PID) {
		t.Fatal("managed live leader was signalled despite being unresolved and protected")
	}
	if !procs.IsAlive(legacyWithinManaged.PID) {
		t.Fatal("attempt2's own legacy-recorded identity was signalled despite attempt2's managed evidence being unresolved")
	}
	if path, _ := attemptFile(home, "run1", "attempt2", identitiesFile); !fileExists(t, path) {
		t.Fatal("attempt2's identities file was deleted despite attempt2's managed evidence being unresolved")
	}
	if spy.resets != 0 {
		t.Fatalf("resets = %d, want 0 (unresolved managed evidence must block replay even alongside a swept legacy attempt)", spy.resets)
	}
	run := getRecoveryRun(t, p)
	if run.State != core.RunNeedsReconcile {
		t.Fatalf("run.State = %s, want needs_reconcile", run.State)
	}
}

// TestRecover_MissingFinalLaunchInMultiAgentPipeline_NeverResetsAndParksNeedsReconcile
// proves gap (c) directly: an attempt whose earlier managed stage ("0/
// run_agent") already has safe, fenced evidence is thereby proven
// enrolled in managed launch, not legacy -- so its own currently active
// step, persisted with its own real launch identity ("1/run_agent") at
// original dispatch, having no matching directory at all is incomplete
// managed evidence, never the same thing as a legitimate never-managed
// case. Recover must not accept "every launch directory that happens to
// exist is safe" as proof that this specific active step was never
// attempted.
func TestRecover_MissingFinalLaunchInMultiAgentPipeline_NeverResetsAndParksNeedsReconcile(t *testing.T) {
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

	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "review", Kind: core.StepRunAgent, Status: stepInProgress, LaunchID: "1/run_agent"}); err != nil {
		t.Fatal(err)
	}
	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 0 {
		t.Fatalf("resets = %d, want 0 (the active run_agent stage's own launch evidence is missing, not merely never-managed)", spy.resets)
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

// TestRecover_FactoryStageRenamedSincePersisting_StillUsesRecordedLaunchID
// proves gap (3): the factory's stage name/order can change between the
// original dispatch and recovery (a rename, a reorder, or a stage
// removed entirely) without ever affecting this decision, because
// Recover never reconstructs a launch identity from the current
// factory at all -- it only ever uses the exact LaunchID persisted at
// original dispatch. Here the step's own Stage name ("write") no
// longer appears anywhere in the factory Recover is given, yet the
// persisted LaunchID ("0/run_agent") still correctly matches real,
// safe evidence and still allows reset.
func TestRecover_FactoryStageRenamedSincePersisting_StillUsesRecordedLaunchID(t *testing.T) {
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

	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "write", Kind: core.StepRunAgent, Status: stepInProgress, LaunchID: "0/run_agent"}); err != nil {
		t.Fatal(err)
	}
	renamedFactoryLoad := LoadResult{Factory: csfs.Factory{Name: "demo", Pipeline: csfs.Pipeline{Stages: []csfs.Stage{{Name: "renamed-first-stage"}, {Name: "write"}}}}}
	if err := p.Recover(context.Background(), renamedFactoryLoad, "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 1 {
		t.Fatalf("resets = %d, want 1 (persisted LaunchID must be used as-is, never reconstructed from the current factory's stage order)", spy.resets)
	}
	stepRecord, err := readStep(home, "run1", "attempt1")
	if err != nil || stepRecord.Status != stepResetDone {
		t.Fatalf("record=%+v err=%v", stepRecord, err)
	}
}

// TestRecover_NonDirectoryAtExpectedActiveStepPath_NeverAcceptedAsEvidence
// proves gap (1): a regular file (or, in spirit, a symlink -- both are
// non-directory fs.DirEntry values os.ReadDir reports without following)
// placed exactly where the active step's real launch directory would be
// is never accepted in its place. ownershipReplaySafe only ever matches
// a directory entry it has itself run through reconcileLaunch's real
// verification; a non-directory is skipped before that match is even
// attempted, so it can never satisfy activeStepID, and the sibling safe
// stage's own presence must not paper over the missing real evidence.
func TestRecover_NonDirectoryAtExpectedActiveStepPath_NeverAcceptedAsEvidence(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy

	// An earlier, genuinely safe stage, proving this attempt is enrolled
	// in managed launch.
	safeDir, err := ownership.LaunchDir(home, "attempt1", "0/run_agent")
	if err != nil {
		t.Fatal(err)
	}
	if err := ownership.EnsureDir(home, safeDir); err != nil {
		t.Fatal(err)
	}
	helper := deadProcess(t)
	safeRecord := ownership.Record{Attempt: filepath.Base(safeDir), Generation: 7, Nonce: "n", HelperPID: helper.PID, HelperStart: helper.StartTime}
	if err := ownership.Reserve(context.Background(), safeDir, safeRecord); err != nil {
		t.Fatal(err)
	}

	// The active step's own expected launch directory is instead a
	// plain regular file -- never a real, verifiable ownership record.
	activeDir, err := ownership.LaunchDir(home, "attempt1", "1/run_agent")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(activeDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(activeDir, []byte("not a real launch record"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "review", Kind: core.StepRunAgent, Status: stepInProgress, LaunchID: "1/run_agent"}); err != nil {
		t.Fatal(err)
	}
	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 0 {
		t.Fatalf("resets = %d, want 0 (a non-directory at the active step's expected path must never be accepted as its launch evidence)", spy.resets)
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

// TestRecover_EarlierAttemptMissingActiveStageEvidence_BlocksLaterAttemptReplay
// proves gap (2): activeStepIDFor is evaluated for every attempt's own
// persisted step record, not only the single attempt Recover selects as
// "current". attempt1 (earlier) has its own safe, earlier stage (proving
// it is managed) plus its own currently-recorded active step, persisted
// with its own real LaunchID, that has no matching evidence at all --
// exactly the "earlier safe stage, missing active stage" case the old
// code (which only ever checked the one, last-selected current attempt)
// missed. attempt2 is a wholly separate, purely legacy attempt. Even
// though attempt2 is the one Recover selects as current, attempt1's own
// unresolved evidence must still block attempt2's replay.
func TestRecover_EarlierAttemptMissingActiveStageEvidence_BlocksLaterAttemptReplay(t *testing.T) {
	p, home, manager := recoveryFixture(t, core.RunRunning, "attempt1", "attempt2")
	spy := &countingWorktrees{Manager: manager}
	p.options.Worktrees = spy

	safeDir, err := ownership.LaunchDir(home, "attempt1", "0/run_agent")
	if err != nil {
		t.Fatal(err)
	}
	if err := ownership.EnsureDir(home, safeDir); err != nil {
		t.Fatal(err)
	}
	helper := deadProcess(t)
	safeRecord := ownership.Record{Attempt: filepath.Base(safeDir), Generation: 7, Nonce: "n", HelperPID: helper.PID, HelperStart: helper.StartTime}
	if err := ownership.Reserve(context.Background(), safeDir, safeRecord); err != nil {
		t.Fatal(err)
	}
	if err := writeStep(home, "run1", "attempt1", interruptedStep{Stage: "review", Kind: core.StepRunAgent, Status: stepInProgress, LaunchID: "1/run_agent"}); err != nil {
		t.Fatal(err)
	}

	if err := writeStep(home, "run1", "attempt2", interruptedStep{Stage: "write", Kind: core.StepRunAgent, Status: stepInProgress, LaunchID: "0/run_agent"}); err != nil {
		t.Fatal(err)
	}
	if err := p.Recover(context.Background(), recoveryLoad(), "run1"); err != nil {
		t.Fatal(err)
	}
	if spy.resets != 0 {
		t.Fatalf("resets = %d, want 0 (attempt1's own missing active-stage evidence must block attempt2's replay even though attempt2 is the selected current attempt)", spy.resets)
	}
	run := getRecoveryRun(t, p)
	stepRecord, err := readStep(home, "run1", "attempt2")
	if err != nil {
		t.Fatal(err)
	}
	if run.State != core.RunNeedsReconcile || stepRecord.Status != stepNeedsReconcile {
		t.Fatalf("run=%+v record=%+v", run, stepRecord)
	}
}
