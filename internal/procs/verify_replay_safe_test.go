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
// proves the positive half of Factory #100's K2/K3 gap closure: a launch
// that crossed authorization (RunningPhase) and whose agent genuinely
// exited is fenced -- durably, idempotently -- once independent drain
// proof confirms it, exactly the evidence ownership.Recover alone
// refuses to act on. drainProofFullCoverage is pinned per subtest,
// exactly as TestRequestDrainProof_FailsClosedDespiteGenuineCleanup
// already does, rather than left at the host platform's compiled
// default (true only on Linux; see drain_proof_darwin.go): "full
// coverage" below is the contract every platform except Darwin gets,
// and "no full coverage" is Darwin's own pinned limitation (no
// subreaper-based descendant adoption to fold into nil-CleanupErr),
// so both of this decision's platform contracts are proven on
// whichever OS actually runs this test.
func TestVerifyLaunchReplaySafe_DrainProofFencesCrossedAuthorizationLaunch(t *testing.T) {
	t.Run("full coverage", func(t *testing.T) {
		origCoverage := drainProofFullCoverage
		drainProofFullCoverage = true
		defer func() { drainProofFullCoverage = origCoverage }()
		origGrace := drainProofGrace
		drainProofGrace = 300 * time.Millisecond
		defer func() { drainProofGrace = origGrace }()

		ctx, dir, record, h := launchFencedWithAgent(t, "waitability-child-fast")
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

		// Idempotent: a second call sees the already-Fenced record and
		// agrees, never re-querying drain proof (the helper's listener
		// may already be gone by now) and never erroring on its own
		// prior work.
		decision, err = VerifyLaunchReplaySafe(ctx, dir)
		if err != nil || decision != ownership.FencedDecision {
			t.Fatalf("second VerifyLaunchReplaySafe = %v, %v; want FencedDecision, nil", decision, err)
		}
	})

	// Darwin's own pinned contract: RequestDrainProof can never report
	// DrainProofDrained there (drainProofFullCoverage is compiled false
	// on darwin -- drain_proof_darwin.go:18 -- so drainProofServer.handle,
	// drain_proof.go:154, always answers Uncertain), so this same genuine
	// cleanup must still leave VerifyLaunchReplaySafe at Reconcile with
	// the crossed-authorization record untouched -- the "unsupported
	// Darwin can never cause unsafe replay" guarantee, proven
	// deterministically on whichever OS runs this test.
	t.Run("no full coverage (darwin)", func(t *testing.T) {
		origCoverage := drainProofFullCoverage
		drainProofFullCoverage = false
		defer func() { drainProofFullCoverage = origCoverage }()
		origGrace := drainProofGrace
		drainProofGrace = 300 * time.Millisecond
		defer func() { drainProofGrace = origGrace }()

		ctx, dir, record, h := launchFencedWithAgent(t, "waitability-child-fast")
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

// TestVerifyLaunchReplaySafe_LiveAgentNeverFenced proves the live-leader
// guarantee survives this change: while the agent is still genuinely
// running, VerifyLaunchReplaySafe must never fence the launch or treat
// it as safe to replay, and must never touch the retained evidence.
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

// TestVerifyLaunchReplaySafe_InconclusiveProofNeverFences proves the
// fail-closed default: once the helper's own bounded grace window has
// elapsed and no query can reach it, VerifyLaunchReplaySafe must report
// Reconcile -- never a guessed Fenced from a stale or reused address --
// and must leave the crossed-authorization record exactly as it was.
func TestVerifyLaunchReplaySafe_InconclusiveProofNeverFences(t *testing.T) {
	origGrace := drainProofGrace
	drainProofGrace = 50 * time.Millisecond
	defer func() { drainProofGrace = origGrace }()

	ctx, dir, record, h := launchFencedWithAgent(t, "waitability-child-fast")
	if _, err := h.Wait(ctx); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	t.Cleanup(h.Close)
	// Past the grace window the helper has exited and released its
	// drain-proof listener.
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
// this function changes nothing for a launch that never crossed
// authorization: it still fences via plain ownership.Recover, without
// ever reaching for drain proof (there would be no agent PID to query
// about).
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
