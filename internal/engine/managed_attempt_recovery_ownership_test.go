//go:build linux || darwin

package engine_test

import (
	"context"
	"errors"
	"os"
	osexec "os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/ownership"
	"github.com/onrise-factory/runtime/internal/procs"
)

// reserveOwnershipEvidence creates attemptID's launch directory and reserves
// (but never launches) a real ownership.Record there: launch evidence that
// proves the helper never crossed authorization, so ownership.Recover's own
// verdict is FencedDecision. It returns the directory and the exact record
// reserved, so a caller that goes on to call ownership.Launch reuses the
// identical helper identity sameLaunch requires rather than minting a
// second, possibly mismatched one.
func reserveOwnershipEvidence(t *testing.T, eng *engine.Engine, attemptID string, generation uint64) (string, ownership.Record) {
	t.Helper()
	dir, err := engine.OwnershipLaunchDirForTest(eng, attemptID)
	if err != nil {
		t.Fatalf("OwnershipLaunchDirForTest: %v", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir launch dir: %v", err)
	}
	record := ownership.Record{Attempt: filepath.Base(dir), Generation: generation, Nonce: "launch-token", HelperPID: os.Getpid(), HelperStart: time.Now().Unix()}
	if err := ownership.Reserve(context.Background(), dir, record); err != nil {
		t.Fatalf("ownership.Reserve: %v", err)
	}
	return dir, record
}

// TestStart_WithManagedGeneration_BindsManagedRow proves the other half of
// Factory #100's activation: an Engine opened with WithManagedGeneration
// (the pipeline's own durable ownership.BindGeneration value) makes Start
// bind a managed row at that generation, instead of the legacy unmanaged
// one -- the engine-side half of wiring the pipeline's durable generation
// through to the verified ownership layer. A managed attempt with no
// admission proof parks fail-closed (the existing, unchanged guarantee),
// so this proves the binding by reading the row directly rather than
// waiting for Start to return.
func TestStart_WithManagedGeneration_BindsManagedRow(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "start-managed-generation")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	generation, err := ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}

	exec := &countedExecutor{}
	eng, err := engine.Open(context.Background(), root, store, exec, engine.WithManagedGeneration(generation))
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	startErr := make(chan error, 1)
	go func() { startErr <- eng.Start(context.Background(), run.ID, attempt, "") }()
	pollUntil(t, core.RunNeedsReconcile, func() core.RunState { return getRun(t, store, run.ID).State })

	managed, generation, err := engine.ManagedAttemptForTest(context.Background(), eng, string(attempt.ID))
	if err != nil {
		t.Fatalf("ManagedAttemptForTest: %v", err)
	}
	if !managed || generation == 0 {
		t.Fatalf("managed=%v generation=%d, want managed=true nonzero generation", managed, generation)
	}
	if n := exec.calls.Load(); n != 0 {
		t.Fatalf("executor calls = %d, want 0 (parked fail-closed, no admission proof given)", n)
	}

	if err := eng.Cancel(context.Background(), run.ID, attempt, getRun(t, store, run.ID).Version); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	select {
	case err := <-startErr:
		_ = err // Cancel's own Store write already decided the run's outcome; this only proves Start's blocked goroutine unblocked.
	case <-time.After(2 * time.Second):
		t.Fatal("Start's blocked goroutine never returned after Cancel")
	}
}

// TestRecover_ManagedAttemptNeverLaunched_OwnershipProvesSafeReplay proves
// Recover's own ownership-verified admission: a managed attempt whose
// launch evidence never crossed authorization (Reserved, never Launched)
// is provably safe to replay, so Recover admits it itself and dispatches
// the step -- Factory #100's activation, closing the "separate
// out-of-scope activation branch" AdmitManagedAttempt's doc comment
// describes.
func TestRecover_ManagedAttemptNeverLaunched_OwnershipProvesSafeReplay(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "recover-managed-ownership-fenced")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	generation, err := ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}

	exec := &countedExecutor{}
	eng, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, generation); err != nil {
		t.Fatalf("bind: %v", err)
	}
	reserveOwnershipEvidence(t, eng, string(attempt.ID), generation)

	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, run.ID).State })
	if n := exec.calls.Load(); n != 1 {
		t.Fatalf("executor calls = %d, want 1 (ownership proved safe replay)", n)
	}
}

// TestRecover_ManagedAttemptLaunchedAndRunning_OwnershipKeepsNeedsReconcile
// proves the other half of the same seam: launch evidence that proves the
// helper DID cross authorization (Running) cannot be proven safe to replay
// by Recover alone, so the attempt still parks at needs_reconcile with no
// signal sent and no step dispatched -- unchanged from before activation.
func TestRecover_ManagedAttemptLaunchedAndRunning_OwnershipKeepsNeedsReconcile(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "recover-managed-ownership-running")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	generation, err := ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}

	exec := &countedExecutor{}
	eng, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, generation); err != nil {
		t.Fatalf("bind: %v", err)
	}
	dir, record := reserveOwnershipEvidence(t, eng, string(attempt.ID), generation)
	if err := ownership.Launch(context.Background(), dir, record, func() (int, error) { return 424242, nil }); err != nil {
		t.Fatalf("ownership.Launch: %v", err)
	}

	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if n := exec.calls.Load(); n != 0 {
		t.Fatalf("executor calls = %d, want 0 (live/uncertain ownership must never be replayed)", n)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunNeedsReconcile {
		t.Fatalf("run state = %q, want %q", got, core.RunNeedsReconcile)
	}
}

// TestRecover_ManagedAttemptLaunchedAndRunning_DrainProofProvesSafeReplay
// proves Factory #100's activation unit: a managed attempt's launch that
// DID cross authorization (Running, with its own real agent PID) is no
// longer stuck at needs_reconcile forever once the exact helper that
// launch names is still reachable and gives real, kernel-verified
// DrainProofDrained evidence for it -- procs.VerifyLaunchReplaySafe
// (ownership.FenceDrained, via internal/drainpeer), now Engine.Recover's
// own ownershipRecover default. This uses a genuine, separate helper
// process (procs.LaunchFenced) and its real drain-proof socket, never a
// fabricated PID or a test-only switch. The agent is "sh -c cat
// >/dev/null", blocked on its own stdin: the test controls its exit
// deterministically, by closing stdin only once it has confirmed the
// real, launched record from disk, rather than racing an immediately
// exiting command against LaunchFenced's own process-group capture.
// TestRecover_ManagedAttemptLaunchedAndRunning_OwnershipKeepsNeedsReconcile
// above proves the same gate still refuses when no such proof exists.
func TestRecover_ManagedAttemptLaunchedAndRunning_DrainProofProvesSafeReplay(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("DrainProofDrained (full coverage) is Linux-only; see TestRecover_ManagedAttemptLaunchedAndRunning_UnreachableDrainProofKeepsNeedsReconcile for Darwin's pinned filesystem-path limitation")
	}
	root, store := openRootedStore(t)
	run := createRun(t, store, "recover-managed-drain-proof")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	generation, err := ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}

	countedExec := &countedExecutor{}
	eng, err := engine.Open(context.Background(), root, store, countedExec)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, generation); err != nil {
		t.Fatalf("bind: %v", err)
	}

	dir, err := engine.OwnershipLaunchDirForTest(eng, string(attempt.ID))
	if err != nil {
		t.Fatalf("OwnershipLaunchDirForTest: %v", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir launch dir: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	permit := ownership.Record{Attempt: filepath.Base(dir), Generation: generation, Nonce: "drain-proof-nonce"}
	// Blocks on stdin instead of exiting immediately, so this test
	// controls exactly when the agent goes away: it stays alive (and
	// thus Getpgid-observable, matching the exact fixture rationale
	// internal/procs's own block-until-stdin-eof helper mode documents)
	// until stdin is closed below, then exits cleanly with no output.
	agent := osexec.Command("/bin/sh", "-c", "cat >/dev/null")
	// "true" is resolved via PATH, not hardcoded to /bin/true: Darwin
	// has no /bin/true (it lives at /usr/bin/true there), the same
	// portable-lookup convention startZombieProcess already uses in
	// internal/procs/helper_test.go.
	probe, err := osexec.LookPath("true")
	if err != nil {
		t.Fatalf("LookPath(true): %v", err)
	}
	handle, err := procs.LaunchFenced(ctx, osexec.Command(probe), agent, dir, permit) //nolint:gosec // test-only: probe is "true" resolved via LookPath, not attacker-controlled
	if err != nil {
		t.Fatalf("procs.LaunchFenced: %v", err)
	}
	defer handle.Close()
	if _, err := handle.ResolveStartup(ctx); err != nil {
		t.Fatalf("ResolveStartup: %v", err)
	}

	record, err := func() (ownership.Record, error) {
		lock, err := ownership.Acquire(ctx, dir)
		if err != nil {
			return ownership.Record{}, err
		}
		defer func() { _ = lock.Close() }()
		return lock.Read()
	}()
	if err != nil {
		t.Fatalf("read launched record: %v", err)
	}
	if record.Phase != ownership.RunningPhase || record.AgentPID <= 0 {
		t.Fatalf("record not genuinely launched: %+v", record)
	}

	// Only now, with the real launch identity confirmed from disk, let
	// the agent exit and the helper conclude its own drain.
	if err := handle.Stdin.Close(); err != nil {
		t.Fatalf("close agent stdin: %v", err)
	}
	if _, err := handle.Wait(ctx); err != nil {
		t.Fatalf("Wait: %v", err)
	}

	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, run.ID).State })
	if n := countedExec.calls.Load(); n != 1 {
		t.Fatalf("executor calls = %d, want 1 (real kernel-verified drain proof independently proved safe replay)", n)
	}
}

// TestRecover_ManagedAttemptLaunchedAndRunning_UnreachableDrainProofKeepsNeedsReconcile
// is Darwin's half of the pair above, using the real, full-length
// engine-managed attempt/launch path (ownership.LaunchDir via
// engine.OwnershipLaunchDirForTest), not a shortened test fixture --
// because on Darwin that real path is itself the limitation: Darwin's
// drain-proof listener binds to a filesystem path
// (drainpeer_darwin.go's DialAddr, unchanged by this PR), and the
// fixed "attempts/a-<hex attempt id>/launches/l-<hex step id>/procs-
// drain.sock" suffix this production layout always produces is itself
// already ~123 bytes -- over Darwin's 104-byte sun_path limit before
// any ONRISE_HOME prefix is even added. So the listener genuinely
// never binds (startDrainProofServer's own documented non-fatal
// no-op), and a real query against it genuinely fails to connect: an
// unavailable proof, never a decoded DrainProofUncertain reply, and
// this test must not call it that. (Darwin's own DrainProofUncertain
// *reply* case -- a short-pathed real helper that does reach
// conclusion -- is proved directly over its real socket by
// internal/procs's TestVerifyLaunchReplaySafe_DrainProofFencesCrossedAuthorizationLaunch/no_full_coverage_(darwin),
// which VerifyLaunchReplaySafe (Engine.Recover's own default) also
// goes through; this test is Engine.Recover's complementary
// "unavailable" branch of the same fail-closed contract, with a real
// agent that genuinely exited.) VerifyLaunchReplaySafe folds this
// connection failure into the same Reconcile/ErrReconciliationRequired
// outcome as an explicit Uncertain reply (see its own doc comment:
// "fail closed on ... missing helper"), so the run still parks at
// needs_reconcile with nothing dispatched, exactly like
// TestRecover_ManagedAttemptLaunchedAndRunning_OwnershipKeepsNeedsReconcile.
// Runs only on Darwin: on Linux the identical real path's drain-proof
// listener binds via the abstract namespace regardless of length and
// genuinely concludes DrainProofDrained (the sibling test above).
func TestRecover_ManagedAttemptLaunchedAndRunning_UnreachableDrainProofKeepsNeedsReconcile(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the real engine launch path's drain-proof socket is unreachable only under Darwin's own pinned filesystem-path limitation; see the DrainProofDrained sibling test for Linux")
	}
	root, store := openRootedStore(t)
	run := createRun(t, store, "recover-managed-drain-proof-unreachable")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	generation, err := ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}

	countedExec := &countedExecutor{}
	eng, err := engine.Open(context.Background(), root, store, countedExec)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })

	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, generation); err != nil {
		t.Fatalf("bind: %v", err)
	}

	dir, err := engine.OwnershipLaunchDirForTest(eng, string(attempt.ID))
	if err != nil {
		t.Fatalf("OwnershipLaunchDirForTest: %v", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir launch dir: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	permit := ownership.Record{Attempt: filepath.Base(dir), Generation: generation, Nonce: "drain-proof-unreachable-nonce"}
	agent := osexec.Command("/bin/sh", "-c", "cat >/dev/null")
	probe, err := osexec.LookPath("true")
	if err != nil {
		t.Fatalf("LookPath(true): %v", err)
	}
	handle, err := procs.LaunchFenced(ctx, osexec.Command(probe), agent, dir, permit) //nolint:gosec // test-only: probe is "true" resolved via LookPath, not attacker-controlled
	if err != nil {
		t.Fatalf("procs.LaunchFenced: %v", err)
	}
	defer handle.Close()
	if _, err := handle.ResolveStartup(ctx); err != nil {
		t.Fatalf("ResolveStartup: %v", err)
	}

	record, err := func() (ownership.Record, error) {
		lock, err := ownership.Acquire(ctx, dir)
		if err != nil {
			return ownership.Record{}, err
		}
		defer func() { _ = lock.Close() }()
		return lock.Read()
	}()
	if err != nil {
		t.Fatalf("read launched record: %v", err)
	}
	if record.Phase != ownership.RunningPhase || record.AgentPID <= 0 {
		t.Fatalf("record not genuinely launched: %+v", record)
	}

	// Only now, with the real launch identity confirmed from disk, let
	// the agent genuinely exit.
	if err := handle.Stdin.Close(); err != nil {
		t.Fatalf("close agent stdin: %v", err)
	}
	if _, err := handle.Wait(ctx); err != nil {
		t.Fatalf("Wait: %v", err)
	}

	// Verify the precondition this test actually depends on, rather
	// than assuming it from prose: dir is the real engine launch path,
	// not a shortened fixture, so its own drain-proof socket path
	// (drainpeer_darwin.go's DialAddr: dir joined with its fixed
	// "procs-drain.sock" name) must itself already exceed Darwin's
	// documented 104-byte sun_path limit. If a future layout change
	// ever shortens this below the limit, this test must fail loudly
	// here instead of silently asserting the wrong thing below.
	const darwinSunPathLimit = 104             // see drainpeer_darwin.go's own DialAddr doc comment
	const drainSocketName = "procs-drain.sock" // drainpeer_darwin.go's unexported drainSocketName
	if socketPath := filepath.Join(dir, drainSocketName); len(socketPath) <= darwinSunPathLimit {
		t.Fatalf("launch dir %q (socket path %q, %d bytes) no longer exceeds Darwin's %d-byte sun_path limit; this test's unreachable-socket precondition no longer holds", dir, socketPath, len(socketPath), darwinSunPathLimit)
	}

	// Confirm, directly against the real socket, exactly what this test
	// depends on: a dial/connect failure, never a decoded status, and
	// specifically not context cancellation or an identity-mismatch
	// rejection (procs.ErrDrainProofPeerUnverified) -- either of which
	// would be a different failure this test must not silently accept
	// as proof of the overlong-path limitation.
	req := procs.DrainProofRequest{HelperPID: record.HelperPID, HelperStart: record.HelperStart, Generation: record.Generation, Nonce: record.Nonce, AgentPID: record.AgentPID}
	reply, rerr := procs.RequestDrainProof(ctx, dir, req)
	if rerr == nil {
		t.Fatalf("expected the overlong real launch path to make the drain-proof socket unreachable, got a reply instead: %+v", reply)
	}
	if ctx.Err() != nil {
		t.Fatalf("RequestDrainProof failed because ctx was done (%v), not because the socket is unreachable", ctx.Err())
	}
	if errors.Is(rerr, procs.ErrDrainProofPeerUnverified) {
		t.Fatalf("RequestDrainProof failed on peer identity verification, not the expected dial failure: %v", rerr)
	}
	if !strings.Contains(rerr.Error(), "drain proof dial") {
		t.Fatalf("RequestDrainProof error = %v, want a dial failure (the expected consequence of the overlong path)", rerr)
	}

	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if n := countedExec.calls.Load(); n != 0 {
		t.Fatalf("executor calls = %d, want 0 (unavailable drain proof must never be replayed)", n)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunNeedsReconcile {
		t.Fatalf("run state = %q, want %q", got, core.RunNeedsReconcile)
	}
}

// TestAttemptManagedAndAdmitted_TracksGenuineRecoveryAdmission proves
// host.Executor's own managed-host gate (Engine.AttemptManagedAndAdmitted)
// tracks real state, never a flag a caller could set itself: false for
// a managed row before anything has verified its recovery binding, true
// only once Recover's own replay-safety check -- genuine ownership
// evidence, not a test-only shortcut -- actually admits it.
func TestAttemptManagedAndAdmitted_TracksGenuineRecoveryAdmission(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "attempt-managed-admitted")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	generation, err := ownership.BindGeneration(root, string(attempt.ID))
	if err != nil {
		t.Fatal(err)
	}
	exec := &countedExecutor{}
	eng, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, generation); err != nil {
		t.Fatalf("bind: %v", err)
	}
	if managed, err := eng.AttemptManagedAndAdmitted(string(attempt.ID)); err != nil || managed {
		t.Fatalf("AttemptManagedAndAdmitted before Recover = %v, %v, want false", managed, err)
	}
	reserveOwnershipEvidence(t, eng, string(attempt.ID), generation)
	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, run.ID).State })
	if managed, err := eng.AttemptManagedAndAdmitted(string(attempt.ID)); err != nil || !managed {
		t.Fatalf("AttemptManagedAndAdmitted after genuine Recover admission = %v, %v, want true", managed, err)
	}
}
