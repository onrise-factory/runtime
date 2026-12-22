//go:build linux || darwin

package procs

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/onrise-factory/runtime/internal/ownership"
)

func beginManagedRecord(t *testing.T, dir string, helper, agent Identity) {
	t.Helper()
	lock, err := ownership.Acquire(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	r := ownership.Record{Attempt: filepath.Base(dir), Generation: 1, Nonce: "n", HelperPID: helper.PID, HelperStart: helper.StartTime}
	if err := lock.Begin(r); err != nil {
		t.Fatal(err)
	}
	r.AgentPID, r.AgentStart = agent.PID, agent.StartTime
	if err := lock.Running(r); err != nil {
		t.Fatal(err)
	}
}

func liveManagedRecoveryProcess(t *testing.T) Identity {
	t.Helper()
	cmd := exec.Command("sleep", "30") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	handle, err := Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = handle.Stop(context.Background(), StopOptions{}) })
	go func() { _, _ = handle.Wait() }()
	return handle.Identity()
}

func deadManagedRecoveryProcess(t *testing.T) Identity {
	t.Helper()
	cmd := exec.Command("true") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	handle, err := Start(cmd)
	if err != nil {
		t.Fatal(err)
	}
	id := handle.Identity()
	if _, err := handle.Wait(); err != nil {
		t.Fatal(err)
	}
	return id
}

// TestRecoverManagedAttempt_NeverLaunchedIsReplaySafe proves an attempt
// still Reserved (never crossed launch authorization) is independently
// safe to replay, delegating to the already-reviewed ownership.Recover
// fencing semantics.
func TestRecoverManagedAttempt_NeverLaunchedIsReplaySafe(t *testing.T) {
	dir := t.TempDir()
	if err := ownership.Reserve(context.Background(), dir, ownership.Record{Attempt: filepath.Base(dir), Generation: 1, Nonce: "n", HelperPID: 1, HelperStart: 1}); err != nil {
		t.Fatal(err)
	}
	decision, err := RecoverManagedAttempt(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if decision != ReplaySafe {
		t.Fatalf("decision = %v, want ReplaySafe", decision)
	}
}

// TestRecoverManagedAttempt_LiveHelperIsReconcileRequiredWithoutSignal
// proves a live helper is never raced or duplicated: the function must
// return ReconcileRequired and leave both processes alone.
func TestRecoverManagedAttempt_LiveHelperIsReconcileRequiredWithoutSignal(t *testing.T) {
	dir := t.TempDir()
	helper, agent := liveManagedRecoveryProcess(t), liveManagedRecoveryProcess(t)
	beginManagedRecord(t, dir, helper, agent)

	decision, err := RecoverManagedAttempt(context.Background(), dir)
	if decision != ReconcileRequired {
		t.Fatalf("decision = %v, want ReconcileRequired", decision)
	}
	if !errors.Is(err, ErrLiveHelper) {
		t.Fatalf("err = %v, want ErrLiveHelper", err)
	}
	if !IsAlive(helper.PID) || !IsAlive(agent.PID) {
		t.Fatal("a process was signalled while the helper is still alive")
	}
}

// TestRecoverManagedAttempt_DeadHelperDeadAgentIsReplaySafe proves that
// when both the helper and its agent are independently confirmed gone,
// nothing needs to be signalled and replay is safe.
func TestRecoverManagedAttempt_DeadHelperDeadAgentIsReplaySafe(t *testing.T) {
	dir := t.TempDir()
	beginManagedRecord(t, dir, deadManagedRecoveryProcess(t), deadManagedRecoveryProcess(t))

	decision, err := RecoverManagedAttempt(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if decision != ReplaySafe {
		t.Fatalf("decision = %v, want ReplaySafe", decision)
	}
}

// TestRecoverManagedAttempt_DeadHelperLiveAgentStopsSurvivorFirst is
// Factory #100's "verified cleanup before replay" guarantee at the
// procs layer: a survivor independently confirmed alive by PID and
// start time is stopped before ReplaySafe is ever returned.
func TestRecoverManagedAttempt_DeadHelperLiveAgentStopsSurvivorFirst(t *testing.T) {
	dir := t.TempDir()
	survivor := liveManagedRecoveryProcess(t)
	beginManagedRecord(t, dir, deadManagedRecoveryProcess(t), survivor)

	decision, err := RecoverManagedAttempt(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if decision != ReplaySafe {
		t.Fatalf("decision = %v, want ReplaySafe", decision)
	}
	if IsAlive(survivor.PID) {
		t.Fatal("verified survivor was not stopped")
	}
}
