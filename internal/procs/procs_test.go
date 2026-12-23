package procs

import (
	"context"
	"errors"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestStart_ReturnsIdentityWithPIDAndGroupIDEqual(t *testing.T) {
	cmd := exec.Command("sleep", "5") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	h, err := Start(cmd)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	ensureHandleCleanup(t, h)

	id := h.Identity()
	if id.PID <= 0 {
		t.Fatalf("Identity.PID = %d, want positive", id.PID)
	}
	if id.GroupID != id.PID {
		t.Fatalf("Identity.GroupID = %d, want %d (equal to PID)", id.GroupID, id.PID)
	}

	if err := h.Stop(context.Background(), StopOptions{Grace: 200 * time.Millisecond}); err != nil {
		t.Errorf("Stop: %v", err)
	}
}

func TestStart_SucceedsForImmediatelyExitingCommand(t *testing.T) {
	// "true" exits essentially instantly, so across enough iterations
	// readStartTime(pid) is very likely to run after the kernel has
	// already turned the process into a zombie (exited, not yet reaped
	// by this same Start call). Start must still succeed and hand back a
	// working handle: the zombie policy belongs to the liveness lookup
	// FindStale/StopIdentity use, not to the reader Start itself uses.
	for i := range 200 {
		cmd := exec.Command("true") //nolint:gosec // test-only: fixed args, no attacker-controlled input
		h, err := Start(cmd)
		if err != nil {
			t.Fatalf("iteration %d: Start: %v", i, err)
		}
		if h == nil {
			t.Fatalf("iteration %d: Start returned a nil handle with a nil error", i)
		}
		if _, err := h.Wait(); err != nil {
			t.Fatalf("iteration %d: Wait: %v", i, err)
		}
	}
}

func TestStart_ReadStartTimeFails_KillsAndReapsBeforeReturning(t *testing.T) {
	orig := readStartTime
	t.Cleanup(func() { readStartTime = orig })

	boom := errors.New("boom")
	readStartTime = func(int) (int64, error) { return 0, boom }

	cmd := helperCommand("sleep-ignore-term")
	h, err := Start(cmd)
	if h != nil {
		t.Errorf("Start returned a non-nil handle on readStartTime failure")
	}
	if !errors.Is(err, boom) {
		t.Fatalf("Start err = %v, want %v", err, boom)
	}

	// Start() launched the process before the injected readStartTime
	// failure; it must not be left running just because Start reported an
	// error.
	deadline := time.Now().Add(5 * time.Second)
	for !processGone(cmd.Process.Pid) {
		if time.Now().After(deadline) {
			t.Fatalf("process %d still alive after Start failed", cmd.Process.Pid)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestGroupIsEmpty_ZombieOnlyGroup_StaysNotEmptyDuringGrace(t *testing.T) {
	pgid, reap := startZombieProcess(t)
	defer reap()

	// groupIsEmpty is the strict, pre-SIGKILL check used during grace: a
	// zombie still answers kill(-pgid, 0) successfully, so it must NOT
	// treat this zombie-only group as empty. Scanning for zombies before
	// SIGKILL has been sent is not safe (a live member could still fork
	// a new child the scan would miss), which is exactly why that check
	// stays strict, on every platform.
	//
	// This holds on Darwin too: although Darwin's kern.proc.pid sysctl
	// (isZombieDarwin, used elsewhere by IsAlive and defaultLookup) can
	// return an unrecognizable I/O error for an already-reaped pid, a
	// zombie that has NOT been reaped yet is a different case --
	// kill(pid, 0) and kill(-pgid, 0) are long established to return
	// success, not ESRCH, for a not-yet-reaped zombie on BSD-derived
	// kernels (the behavior FreeBSD's own 2004 fix for this was taken
	// from Darwin), the same as on Linux.
	if groupIsEmpty(pgid) {
		t.Errorf("groupIsEmpty(%d) = true, want false during grace for a zombie-only group", pgid)
	}
}

func TestStop_SendsSIGTERMThenSIGKILLAfterGrace_ReturnsWhenGroupEmpty(t *testing.T) {
	h, _ := startReadyHelper(t, "sleep-ignore-term")
	ensureHandleCleanup(t, h)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	grace := 200 * time.Millisecond
	start := time.Now()
	if err := h.Stop(ctx, StopOptions{Grace: grace}); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	elapsed := time.Since(start)

	if elapsed < grace {
		t.Errorf("Stop returned after %s, want >= grace (%s) since SIGTERM is ignored", elapsed, grace)
	}
	if !processGone(h.Identity().PID) {
		t.Errorf("process %d still alive after Stop returned", h.Identity().PID)
	}
}

// TestStop_SIGTERMInconclusiveSignalErr_FallsBackToGroupIsEmpty reproduces
// the CI regression (Factory #100): on Darwin, killpg with a real signal
// (unlike signal 0) aimed at a group holding only an already-exited,
// unreaped zombie leader returns EPERM, not ESRCH. stopGroup's SIGTERM
// send must treat that the same inconclusive way lifecycle.go's
// killAndConfirmAgent already does for its own SIGKILL send: never trust
// it as proof of anything, and let the real group-emptiness probe (here,
// the concurrent reaper in stopLocked plus pollGroupEmpty's signal-0
// check) decide. The command here exits immediately, so by the time
// Stop runs, the reaper goroutine racing stopGroup usually reaps it
// almost at once regardless of host OS; the injected EPERM proves
// stopGroup itself no longer gives up on that error alone.
func TestStop_SIGTERMInconclusiveSignalErr_FallsBackToGroupIsEmpty(t *testing.T) {
	cmd := exec.Command("true") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	h, err := Start(cmd)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	ensureHandleCleanup(t, h)

	orig := signalGroupFn
	var sigtermCalls int32
	signalGroupFn = func(pgid int, sig syscall.Signal) error {
		if sig == syscall.SIGTERM {
			atomic.AddInt32(&sigtermCalls, 1)
			_ = orig(pgid, sig)
			return syscall.EPERM
		}
		return orig(pgid, sig)
	}
	defer func() { signalGroupFn = orig }()

	if err := h.Stop(context.Background(), StopOptions{Grace: 500 * time.Millisecond}); err != nil {
		t.Fatalf("Stop: %v, want nil: an EPERM from the SIGTERM send alone must not fail Stop once the group is confirmed empty", err)
	}
	if atomic.LoadInt32(&sigtermCalls) == 0 {
		t.Fatal("signalGroupFn was never called with SIGTERM")
	}
}

// TestStop_SIGKILLInconclusiveSignalErr_FallsBackToGroupIsEmptyAfterKill is
// the same proof for the SIGKILL send, which stopGroup only reaches once
// grace has elapsed with the group still alive: a helper that ignores
// SIGTERM forces that path, and the injected EPERM proves it does not
// short-circuit Stop before the real, underlying SIGKILL (still sent via
// orig) has a chance to actually empty the group.
func TestStop_SIGKILLInconclusiveSignalErr_FallsBackToGroupIsEmptyAfterKill(t *testing.T) {
	h, _ := startReadyHelper(t, "sleep-ignore-term")
	ensureHandleCleanup(t, h)

	orig := signalGroupFn
	var sigkillCalls int32
	signalGroupFn = func(pgid int, sig syscall.Signal) error {
		if sig == syscall.SIGKILL {
			atomic.AddInt32(&sigkillCalls, 1)
			_ = orig(pgid, sig)
			return syscall.EPERM
		}
		return orig(pgid, sig)
	}
	defer func() { signalGroupFn = orig }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.Stop(ctx, StopOptions{Grace: 100 * time.Millisecond}); err != nil {
		t.Fatalf("Stop: %v, want nil: an EPERM from the SIGKILL send alone must not fail Stop once the group is confirmed empty", err)
	}
	if atomic.LoadInt32(&sigkillCalls) == 0 {
		t.Fatal("signalGroupFn was never called with SIGKILL")
	}
	if !processGone(h.Identity().PID) {
		t.Errorf("process %d still alive after Stop returned", h.Identity().PID)
	}
}

// TestStop_SIGTERMUnexpectedSignalErr_StillPropagates guards against
// overcorrecting the fix above into a blanket ignore: a genuine,
// non-ESRCH/EPERM error from the signal send (e.g. an unrelated OS
// failure) must still fail Stop immediately, without ever polling for
// group emptiness.
func TestStop_SIGTERMUnexpectedSignalErr_StillPropagates(t *testing.T) {
	h, _ := startReadyHelper(t, "sleep-ignore-term")
	ensureHandleCleanup(t, h)

	boom := errors.New("boom")
	orig := signalGroupFn
	signalGroupFn = func(pgid int, sig syscall.Signal) error {
		if sig == syscall.SIGTERM {
			return boom
		}
		return orig(pgid, sig)
	}
	defer func() { signalGroupFn = orig }()

	if err := h.Stop(context.Background(), StopOptions{Grace: 200 * time.Millisecond}); !errors.Is(err, boom) {
		t.Fatalf("Stop err = %v, want %v", err, boom)
	}
}

// withKillConfirmTimeout overrides the package var for the duration of a
// test, restoring it on cleanup, so a test can shrink or grow the budget
// confirmGroupEmptyAfterDeniedKill is bounded by without waiting out the
// real default.
func withKillConfirmTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	orig := killConfirmTimeout
	killConfirmTimeout = d
	t.Cleanup(func() { killConfirmTimeout = orig })
}

// mockDeniedSIGKILL replaces signalGroupFn so SIGTERM and SIGKILL both
// report success/denial without ever touching the real process: neither
// call forwards to the original signalGroup, so the leader is never
// actually sent a real signal by this send path at all -- a true
// simulated denial, not "send a real signal then wrap its result," which
// would leave the fix's bounding and strict-probe behavior unexercised
// (a real SIGKILL would just kill the leader regardless of what error is
// reported for it).
func mockDeniedSIGKILL(t *testing.T) {
	t.Helper()
	orig := signalGroupFn
	signalGroupFn = func(_ int, sig syscall.Signal) error {
		if sig == syscall.SIGKILL {
			return syscall.EPERM
		}
		return nil
	}
	t.Cleanup(func() { signalGroupFn = orig })
}

// TestStop_SIGKILLDeniedWithNoDelivery_BoundedTimeoutPreservesEPERM
// reproduces the two pass-1 blockers together for a leader that
// genuinely never dies on its own and is never actually signalled by
// this send path (SIGTERM and SIGKILL both report success/denial
// without any real delivery): with ctx.Background() -- the context
// several real call sites (internal/executor/host) pass to Stop --
// confirmGroupEmptyAfterDeniedKill must still return within
// killConfirmTimeout rather than hang on pollGroupEmptyNoDeadline (which
// has no deadline but ctx's own), the returned error must still match
// syscall.EPERM via errors.Is (the original signal error is not lost
// behind a bare timeout), and the group must be reported not empty: the
// leader is genuinely still alive, so a false "confirmed empty" here
// would be an unsafe probe result, not merely an inconvenient one.
func TestStop_SIGKILLDeniedWithNoDelivery_BoundedTimeoutPreservesEPERM(t *testing.T) {
	withKillConfirmTimeout(t, 150*time.Millisecond)
	mockDeniedSIGKILL(t)

	h, _ := startReadyHelper(t, "sleep-ignore-term")
	ensureHandleCleanup(t, h)

	// context.Background() deliberately matches the exact shape
	// internal/executor/host's own Stop call sites use.
	start := time.Now()
	err := h.Stop(context.Background(), StopOptions{Grace: 30 * time.Millisecond})
	elapsed := time.Since(start)

	if !errors.Is(err, syscall.EPERM) {
		t.Fatalf("Stop err = %v, want a wrapped syscall.EPERM", err)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("Stop took %s with ctx.Background() and a never-delivered SIGKILL; want bounded by killConfirmTimeout", elapsed)
	}
	if processGone(h.Identity().PID) {
		t.Fatalf("process %d reported gone, but it was genuinely never signalled: false success", h.Identity().PID)
	}
}

// TestStop_SIGKILLDeniedWithNoDelivery_CallerDeadlineStillWins reproduces
// review's pass-2 blocker on the public Stop API: with every real signal
// path Stop can take -- both of stopGroup's own sends and stopLocked's
// last-resort recovery send -- denied and never actually delivered (all
// three go through the single signalGroupFn indirection mockDeniedSIGKILL
// overrides, so nothing in this call graph can kill the target for
// real), a caller's own, tighter ctx deadline firing inside
// confirmGroupEmptyAfterDeniedKill used to hand off to stopLocked's
// forced-SIGKILL-then-unbounded-wait recovery, which would then block
// forever on a leader that is genuinely never reaped -- defeating the
// very deadline that just fired, and the whole point of this test's
// -timeout-bounded CI run.
//
// Stop must instead return within a bounded total time, reporting every
// independent true fact via errors.Is: context.DeadlineExceeded from the
// caller's own ctx (the deadline is honored, not overridden by the
// longer internal killConfirmTimeout budget), syscall.EPERM from the
// forced recovery's own denied send (not silently discarded), and
// ErrCleanupUncertain since the leader's fate is genuinely unconfirmed
// (no lost ownership). The target must still be reported alive: Stop
// never claims a false success, and the regression this reproduces is a
// hang, not a wrong answer.
func TestStop_SIGKILLDeniedWithNoDelivery_CallerDeadlineStillWins(t *testing.T) {
	withKillConfirmTimeout(t, 300*time.Millisecond)
	mockDeniedSIGKILL(t)

	h, _ := startReadyHelper(t, "sleep-ignore-term")
	ensureHandleCleanup(t, h)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()

	start := time.Now()
	err := h.Stop(ctx, StopOptions{Grace: 10 * time.Millisecond})
	elapsed := time.Since(start)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Stop err = %v, want a wrapped context.DeadlineExceeded (the caller's own deadline)", err)
	}
	if !errors.Is(err, syscall.EPERM) {
		t.Fatalf("Stop err = %v, want a wrapped syscall.EPERM from the forced recovery's own denied send", err)
	}
	if !errors.Is(err, ErrCleanupUncertain) {
		t.Fatalf("Stop err = %v, want a wrapped ErrCleanupUncertain: the leader's fate is genuinely unconfirmed", err)
	}
	if elapsed > 3*time.Second {
		t.Fatalf("Stop took %s; want bounded even with every signal path denied and the leader never reaped", elapsed)
	}
	if processGone(h.Identity().PID) {
		t.Fatalf("process %d reported gone, but no path ever actually signalled it: false success", h.Identity().PID)
	}
}

// TestStop_SIGKILLDeniedWithNoDelivery_GroupEmptiesOnItsOwn_Succeeds
// proves the fix still reports the real, documented Darwin scenario as a
// success: the leader here is never killed by this send path (SIGTERM
// and SIGKILL both denied/no-op), but it is a real, short-lived command
// that exits on its own partway through the wait -- exactly like a
// Darwin leader that is already an unreaped zombie by the time a real
// signal send returns EPERM. The strict, zombie-blind groupIsEmpty probe
// must still notice that genuine exit (via the concurrent reaper in
// stopLocked) and report success, proving the fix did not trade the
// original hang/lost-error bugs for a probe that can never succeed.
func TestStop_SIGKILLDeniedWithNoDelivery_GroupEmptiesOnItsOwn_Succeeds(t *testing.T) {
	withKillConfirmTimeout(t, 2*time.Second)
	mockDeniedSIGKILL(t)

	cmd := exec.Command("sh", "-c", "sleep 0.3") //nolint:gosec // test-only: fixed args, no attacker-controlled input
	h, err := Start(cmd)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	ensureHandleCleanup(t, h)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := h.Stop(ctx, StopOptions{Grace: 50 * time.Millisecond}); err != nil {
		t.Fatalf("Stop: %v, want nil: the leader exited on its own and must still be confirmed empty", err)
	}
	if !processGone(h.Identity().PID) {
		t.Fatalf("process %d still alive after Stop returned", h.Identity().PID)
	}
}

func TestStop_GrandchildIgnoringTerm_KilledBySIGKILL_WithinGracePlusTwoSeconds(t *testing.T) {
	// AC4 names a GRANDCHILD that ignores SIGTERM, not the direct child:
	// use spawn-grandchild so the timing bound is measured against the
	// actual scenario the acceptance criterion describes. Once the
	// grandchild is SIGKILLed, groupIsEmptyAfterKill counts it as gone as
	// soon as it is a zombie -- it does not wait for whichever ancestor
	// ends up adopting and reaping it once its own immediate parent has
	// already exited, which is what used to make this test flaky under
	// load.
	h, line := startReadyHelper(t, "spawn-grandchild")
	ensureHandleCleanup(t, h)
	grandchildPID := parseDescendantPID(t, line)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	grace := 200 * time.Millisecond
	start := time.Now()
	if err := h.Stop(ctx, StopOptions{Grace: grace}); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	elapsed := time.Since(start)

	bound := grace + 2*time.Second
	if elapsed > bound {
		t.Errorf("Stop took %s, want <= %s (grace + 2s)", elapsed, bound)
	}
	if !processGone(h.Identity().PID) {
		t.Errorf("child %d still alive after Stop", h.Identity().PID)
	}
	if !processGone(grandchildPID) {
		t.Errorf("grandchild %d still alive after Stop", grandchildPID)
	}
}

func TestStop_ContextCanceledBeforeGraceElapses_StillKillsAndReaps(t *testing.T) {
	h, _ := startReadyHelper(t, "sleep-ignore-term")
	ensureHandleCleanup(t, h)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	// Grace is intentionally much longer than the context's own deadline,
	// so stopGroup is still waiting out the SIGTERM grace period when ctx
	// expires.
	err := h.Stop(ctx, StopOptions{Grace: 5 * time.Second})
	if err == nil {
		t.Fatalf("Stop: want a context error, got nil")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Stop err = %v, want context.DeadlineExceeded", err)
	}

	// Despite returning a context error, Stop must not leave the process
	// (or the reaper goroutine waiting on it) running.
	deadline := time.Now().Add(5 * time.Second)
	for !processGone(h.Identity().PID) {
		if time.Now().After(deadline) {
			t.Fatalf("process %d still alive 5s after Stop returned on context cancellation", h.Identity().PID)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestStop_ChildWithGrandchild_NoSurvivors(t *testing.T) {
	h, line := startReadyHelper(t, "spawn-grandchild")
	ensureHandleCleanup(t, h)
	grandchildPID := parseDescendantPID(t, line)
	t.Cleanup(func() { killAndReap(t, grandchildPID) })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := h.Stop(ctx, StopOptions{Grace: 200 * time.Millisecond}); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	if !processGone(h.Identity().PID) {
		t.Errorf("child %d still alive after Stop", h.Identity().PID)
	}
	if !processGone(grandchildPID) {
		t.Errorf("grandchild %d still alive after Stop", grandchildPID)
	}
}

func TestStop_SetsidDescendant_SurvivesAsDocumentedLimitation(t *testing.T) {
	h, line := startReadyHelper(t, "setsid-detach")
	ensureHandleCleanup(t, h)
	detachedPID := parseDescendantPID(t, line)
	t.Cleanup(func() { killAndReap(t, detachedPID) })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := h.Stop(ctx, StopOptions{Grace: 200 * time.Millisecond}); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	if !processGone(h.Identity().PID) {
		t.Errorf("child %d still alive after Stop", h.Identity().PID)
	}
	if processGone(detachedPID) {
		t.Errorf("setsid descendant %d is gone; this is a pinned, documented limitation: it is expected to survive Stop", detachedPID)
	}
}

// parseDescendantPID parses the "ready <pid>" line written by a helper mode
// that spawns a descendant and reports its PID.
func parseDescendantPID(t *testing.T, line string) int {
	t.Helper()
	fields := strings.Fields(line)
	if len(fields) != 2 {
		t.Fatalf("ready line = %q, want \"ready <pid>\"", line)
	}
	pid, err := strconv.Atoi(fields[1])
	if err != nil {
		t.Fatalf("parsing descendant PID from %q: %v", line, err)
	}
	return pid
}

// killAndReap directly kills a process this package's own API was never
// asked to manage, so a test that intentionally leaves one behind (the
// setsid limitation) does not leak it past the test run.
func killAndReap(t *testing.T, pid int) {
	t.Helper()
	_ = syscall.Kill(pid, syscall.SIGKILL)

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if processGone(pid) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("process %d still alive after SIGKILL and 5s wait", pid)
}

// ensureHandleCleanup registers a safety-net cleanup for h, independent of
// whatever the test's own Stop/StopIdentity call does, so a test that
// fails or panics before or during its own cleanup never leaks a process
// into the rest of the run. It force-kills the group and reaps the
// directly-started process via h.Wait (safe to call whether or not Stop
// already ran): a zombie still answers kill(-pgid, 0) successfully, so
// killing without reaping would not actually free the process.
func ensureHandleCleanup(t *testing.T, h *Handle) {
	t.Helper()
	t.Cleanup(func() {
		_ = syscall.Kill(-h.Identity().GroupID, syscall.SIGKILL)
		_, _ = h.Wait()
	})
}

// processGone reports whether pid is no longer alive: either fully gone
// (ESRCH) or an unreaped zombie. A zombie still answers kill(pid, 0)
// successfully, but it is not alive -- the same distinction
// groupIsEmptyAfterKill draws for Stop itself, once SIGKILL has already
// been sent -- so a caller that only checked ESRCH here could
// see a false "still alive" purely because whichever process has adopted
// an orphaned zombie has not yet gotten around to reaping it, which is
// not something this package's own Stop call waits on any more either.
func processGone(pid int) bool {
	err := syscall.Kill(pid, 0)
	if errors.Is(err, syscall.ESRCH) {
		return true
	}
	if err != nil {
		return false
	}
	zombie, zerr := isZombie(pid)
	return zerr == nil && zombie
}
