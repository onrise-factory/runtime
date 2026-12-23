//go:build linux || darwin

package procs

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/ownership"
)

// TestVerifyLaunchReplaySafe_DrainProofFencesCrossedAuthorizationLaunch
// proves a crossed-authorization launch whose agent genuinely exited
// is fenced once drain proof confirms it.
func TestVerifyLaunchReplaySafe_DrainProofFencesCrossedAuthorizationLaunch(t *testing.T) {
	t.Run("full coverage", func(t *testing.T) {
		origCoverage := drainProofFullCoverage
		drainProofFullCoverage = true
		defer func() { drainProofFullCoverage = origCoverage }()
		origGrace := drainProofGrace
		drainProofGrace = 300 * time.Millisecond
		defer func() { drainProofGrace = origGrace }()

		// LaunchFenced captures the agent's process group before this call
		// returns. drain-replay-gated-exit keeps the agent alive (blocked
		// on its own stdin) through that capture instead of racing it the
		// way waitability-child-fast's immediate exit can on Darwin; only
		// closing h.Stdin here, once the record is already confirmed, lets
		// it exit so the lifecycle -- and drain proof -- can conclude.
		ctx, dir, record, h := launchFencedWithAgent(t, "drain-replay-gated-exit")
		_ = h.Stdin.Close()
		if _, err := h.Wait(ctx); err != nil {
			t.Fatalf("Wait: %v", err)
		}
		t.Cleanup(h.Close)

		req := DrainProofRequest{HelperPID: record.HelperPID, HelperStart: record.HelperStart, Generation: record.Generation, Nonce: record.Nonce, AgentPID: record.AgentPID}
		if reply := pollDrainProofConcluded(ctx, t, dir, req); reply.Status != DrainProofDrained {
			t.Fatalf("never observed DrainProofDrained: %+v", reply)
		}

		decision, err := VerifyLaunchReplaySafe(ctx, dir)
		if err != nil || decision != ownership.FencedDecision {
			t.Fatalf("VerifyLaunchReplaySafe = %v, %v; want FencedDecision, nil", decision, err)
		}
		after := recordFromDisk(t, dir)
		if after.Phase != ownership.Fenced {
			t.Fatalf("record not durably fenced: %+v", after)
		}

		// Idempotent: a second call agrees without re-querying.
		decision, err = VerifyLaunchReplaySafe(ctx, dir)
		if err != nil || decision != ownership.FencedDecision {
			t.Fatalf("second VerifyLaunchReplaySafe = %v, %v; want FencedDecision, nil", decision, err)
		}
	})

	// Darwin's pinned contract: this must still leave Reconcile.
	t.Run("no full coverage (darwin)", func(t *testing.T) {
		origCoverage := drainProofFullCoverage
		drainProofFullCoverage = false
		defer func() { drainProofFullCoverage = origCoverage }()
		origGrace := drainProofGrace
		drainProofGrace = 300 * time.Millisecond
		defer func() { drainProofGrace = origGrace }()

		// See the "full coverage" subtest above for why this uses
		// drain-replay-gated-exit rather than waitability-child-fast.
		ctx, dir, record, h := launchFencedWithAgent(t, "drain-replay-gated-exit")
		_ = h.Stdin.Close()
		if _, err := h.Wait(ctx); err != nil {
			t.Fatalf("Wait: %v", err)
		}
		t.Cleanup(h.Close)

		req := DrainProofRequest{HelperPID: record.HelperPID, HelperStart: record.HelperStart, Generation: record.Generation, Nonce: record.Nonce, AgentPID: record.AgentPID}
		if reply := pollDrainProofConcluded(ctx, t, dir, req); reply.Status != DrainProofUncertain {
			t.Fatalf("status = %q, want uncertain without full coverage despite genuine cleanup", reply.Status)
		}

		decision, err := VerifyLaunchReplaySafe(ctx, dir)
		if decision != ownership.Reconcile || !errors.Is(err, ownership.ErrReconciliationRequired) {
			t.Fatalf("VerifyLaunchReplaySafe = %v, %v; want Reconcile, ErrReconciliationRequired", decision, err)
		}
		after := recordFromDisk(t, dir)
		if after != record {
			t.Fatalf("retained evidence changed despite genuine cleanup without full coverage: before=%+v after=%+v", record, after)
		}
	})
}

// TestVerifyLaunchReplaySafe_LiveAgentNeverFenced proves a running
// agent is never fenced nor its evidence touched.
func TestVerifyLaunchReplaySafe_LiveAgentNeverFenced(t *testing.T) {
	origGrace := drainProofGrace
	drainProofGrace = 2 * time.Second
	defer func() { drainProofGrace = origGrace }()

	ctx, dir, record, h := launchFencedWithAgent(t, "sleep-ignore-term")
	t.Cleanup(func() {
		h.requestStop()
		if !processGone(record.AgentPID) {
			killAndReap(t, record.AgentPID)
		}
		h.Close()
	})

	decision, err := VerifyLaunchReplaySafe(ctx, dir)
	if decision != ownership.Reconcile || !errors.Is(err, ownership.ErrReconciliationRequired) {
		t.Fatalf("VerifyLaunchReplaySafe = %v, %v; want Reconcile, ErrReconciliationRequired", decision, err)
	}
	if processGone(record.AgentPID) {
		t.Fatalf("agent %d unexpectedly exited mid-test; test no longer proves the live case", record.AgentPID)
	}
	after := recordFromDisk(t, dir)
	if after != record {
		t.Fatalf("retained evidence changed for an unproven launch: before=%+v after=%+v", record, after)
	}
}

// TestVerifyLaunchReplaySafe_InconclusiveProofNeverFences proves an
// elapsed grace window reports Reconcile, never a guessed Fenced.
func TestVerifyLaunchReplaySafe_InconclusiveProofNeverFences(t *testing.T) {
	origGrace := drainProofGrace
	drainProofGrace = 50 * time.Millisecond
	defer func() { drainProofGrace = origGrace }()

	// LaunchFenced captures the agent's process group before this call
	// returns. drain-replay-gated-exit keeps the agent alive (blocked
	// on its own stdin) through that capture instead of racing it the
	// way waitability-child-fast's immediate exit can on Darwin; only
	// closing h.Stdin here, once the record is already confirmed, lets
	// it exit so the lifecycle can conclude.
	ctx, dir, record, h := launchFencedWithAgent(t, "drain-replay-gated-exit")
	_ = h.Stdin.Close()
	if _, err := h.Wait(ctx); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	t.Cleanup(h.Close)
	time.Sleep(2 * time.Second)

	decision, err := VerifyLaunchReplaySafe(ctx, dir)
	if decision != ownership.Reconcile || !errors.Is(err, ownership.ErrReconciliationRequired) {
		t.Fatalf("VerifyLaunchReplaySafe = %v, %v; want Reconcile, ErrReconciliationRequired", decision, err)
	}
	after := recordFromDisk(t, dir)
	if after != record {
		t.Fatalf("retained evidence changed on inconclusive proof: before=%+v after=%+v", record, after)
	}
}

// TestVerifyLaunchReplaySafe_NeverAuthorizedStillDefersToRecover proves
// a never-crossed launch still fences via plain ownership.Recover.
func TestVerifyLaunchReplaySafe_NeverAuthorizedStillDefersToRecover(t *testing.T) {
	dir, permit := shortFencedAttempt(t)
	permit.HelperPID, permit.HelperStart = os.Getpid(), 12345
	if err := ownership.Reserve(context.Background(), dir, permit); err != nil {
		t.Fatal(err)
	}
	decision, err := VerifyLaunchReplaySafe(context.Background(), dir)
	if err != nil || decision != ownership.FencedDecision {
		t.Fatalf("VerifyLaunchReplaySafe = %v, %v; want FencedDecision, nil", decision, err)
	}
}
