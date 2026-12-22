//go:build linux || darwin

package procs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/onrise-factory/runtime/internal/ownership"
)

// ErrCleanupUncertain wraps CleanupErr when killAndConfirmAgent cannot
// confirm the group ended up empty: a bounded Wait that timed out or
// failed unexpectedly after SIGKILL, or an inconclusive SIGKILL send
// that groupIsEmpty then failed to confirm as genuine absence.
// Unresolved, actionable state -- never proof the group is gone.
var ErrCleanupUncertain = errors.New("procs: cleanup outcome is uncertain")

// LifecycleOutcome is Run's result. ExitCode/ExitErr and CleanupErr are
// reported separately: a non-zero ExitCode is normal, and a nil
// CleanupErr does not imply a clean exit. CleanupErr non-nil with
// ExitErr nil means the dedicated launch parent deliberately never
// signalled, or could not confirm, the agent's group: actionable,
// unresolved state.
type LifecycleOutcome struct {
	// Cause is "exited" or "observation-failed" (the agent's own,
	// source-confirmed outcome -- never overridden by a caller's ctx or
	// control, however they happen to be set when Run returns), or,
	// when the stop pipe's EOF is what ended it, "canceled"/
	// "control-eof" for the specific caller whose own ctx/control
	// caused that, or "stopped" for any other caller observing the same
	// stop (e.g. a concurrent call whose own ctx never fired).
	Cause  string
	ExitAt time.Time

	ExitCode   int
	ExitErr    error
	CleanupErr error
}

// requestStop closes the caller's end of the lifecycle stop pipe at
// most once, asking the dedicated launch parent -- the agent's actual
// direct OS parent -- to end it. This process never itself signals the
// agent: the parent reacts to the pipe's own EOF.
func (h *LaunchHandle) requestStop() {
	h.stopOnce.Do(func() {
		if h.stop != nil {
			_ = h.stop.Close()
		}
	})
}

// Run blocks until exactly one of three events happens: the agent
// exits on its own, ctx is done, or control is closed or received on.
// control is entirely caller-owned and may be nil. Run never performs
// an early or parallel Wait itself -- the dedicated launch parent is
// the sole waiter and reaper for the whole lifetime of the agent; Run
// only asks it, via the stop pipe, to end that lifetime early, then
// waits (bounded) for its one authoritative exit report. Releasing the
// stop pipe itself is Launch's own background goroutine's job, not
// Run's: it always runs, with or without Run ever being called.
//
// h.exitReady is checked first, without blocking, ahead of any race
// against ctx/control: once the parent's own report has arrived, it is
// authoritative and must never be second-guessed by a ctx or control
// that merely happens to also be ready by the time this call noticed
// -- that would misattribute an exit that already happened. Run may be
// called repeatedly, including concurrently: every call reads the same
// shared report, and requesting a stop is idempotent, so no call can
// interleave with, or duplicate, the parent's own cleanup.
func (h *LaunchHandle) Run(ctx context.Context, control <-chan struct{}) LifecycleOutcome {
	select {
	case <-h.exitReady:
	default:
		select {
		case <-h.exitReady:
		case <-ctx.Done():
			h.requestStop()
		case <-control:
			h.requestStop()
		}
	}

	waitCtx, cancel := context.WithTimeout(context.Background(), waitLimit)
	defer cancel()
	select {
	case <-waitCtx.Done():
		return LifecycleOutcome{Cause: h.localCause(ctx, control, "observation-failed"), CleanupErr: fmt.Errorf("%w: exit report not received", ErrLaunchUncertain)}
	case <-h.exitReady:
	}

	h.mu.RLock()
	reply, ok := h.exitReply, h.exitOK
	h.mu.RUnlock()
	if !ok {
		return LifecycleOutcome{Cause: h.localCause(ctx, control, "observation-failed"), CleanupErr: ErrLaunchUncertain}
	}
	out := LifecycleOutcome{Cause: h.localCause(ctx, control, reply.Outcome), ExitCode: reply.ExitCode, ExitAt: reply.ExitAt}
	if reply.Error != "" {
		out.ExitErr = errors.New(reply.Error)
	}
	if reply.CleanupError != "" {
		out.CleanupErr = fmt.Errorf("%w: %s", ErrCleanupUncertain, reply.CleanupError)
	}
	return out
}

// localCause refines the agent's authoritative outcome into this
// specific caller's own reason for returning now, but only when that
// outcome is "stopped": "exited" and "observation-failed" are never
// overridden, since no ctx or control of any caller's own can make a
// confirmed exit, or a confirmed observation failure, into something
// else. For "stopped", a caller whose own ctx or control is itself
// done/closed reports which; any other concurrent caller -- one whose
// own ctx/control never fired, because some other caller's did --
// reports the generic, still-true "stopped".
func (h *LaunchHandle) localCause(ctx context.Context, control <-chan struct{}, outcome string) string {
	if outcome != "stopped" {
		return outcome
	}
	select {
	case <-ctx.Done():
		return "canceled"
	default:
	}
	select {
	case <-control:
		return "control-eof"
	default:
	}
	return "stopped"
}

// runAgentLifecycle is the dedicated launch parent's sole owner of
// agent for the whole of its life after "ready": it races a
// non-reaping observation of agent's own exit against stop reporting
// that the caller gave up waiting, then hands off to the single
// cleanup path shared by every outcome, and sends exactly one final
// "exit" reply carrying that authoritative outcome.
//
// When fencedDir is non-empty, a confirmed-empty group (cleanupErr ==
// nil) is additionally persisted as this attempt's Complete phase
// before the reply is sent: a disk record saying "complete" that was
// never actually accompanied by a verified-empty group is exactly the
// unproven claim internal/ownership's own contract rejects, so this is
// the one path that may ever write it, and only once killAndConfirmAgent
// itself has already established the group is gone. A failure to
// persist that write is folded into cleanupErr -- callers must never
// learn the group is gone unless the durable record agrees.
func runAgentLifecycle(enc *json.Encoder, agent *exec.Cmd, id Identity, stop *os.File, fencedDir string, permit ownership.Record) {
	outcome := awaitExitOrStop(id, stop)
	exitAt := time.Now()
	waitErr, cleanupErr := killAndConfirmAgent(agent, id, waitLimit)
	if cleanupErr == nil && fencedDir != "" {
		if err := completeOwnership(fencedDir, permit, id); err != nil {
			cleanupErr = fmt.Errorf("%w: record verified cleanup: %v", ErrCleanupUncertain, err)
		}
	}
	code := -1
	if agent.ProcessState != nil {
		code = agent.ProcessState.ExitCode()
	}
	_ = enc.Encode(launchReply{Kind: "exit", PID: id.PID, ExitCode: code, Error: waitErrorExceptExit(waitErr), CleanupError: cleanupErrString(cleanupErr), Outcome: outcome, ExitAt: exitAt})
}

// completeOwnership records permit (with the agent's PID and its own
// start time filled in from id, the same identity killAndConfirmAgent
// just independently confirmed gone) as Complete under fencedDir,
// re-acquiring the same stable lock the rest of this attempt's launch
// already serialized through. Called only after killAndConfirmAgent has
// itself confirmed the group is empty.
func completeOwnership(fencedDir string, permit ownership.Record, id Identity) error {
	l, err := ownership.Acquire(context.Background(), fencedDir)
	if err != nil {
		return err
	}
	defer func() { _ = l.Close() }()
	permit.AgentPID = id.PID
	permit.AgentStart = id.StartTime
	return l.Complete(permit)
}

// awaitExitOrStop blocks until id's own process exits (observed, never
// reaped), that observation itself errors, or stop reports EOF/another
// read error -- whichever is first -- and reports which, as the one
// authoritative source of why the agent's lifecycle is ending: a
// confirmed exit and an observation failure are never conflated, and
// neither is ever reported as "stopped" merely because some caller's
// ctx or control also happened to be ready by the time it checked.
//
// It never signals and never Waits: killAndConfirmAgent alone decides
// and acts once this returns, so a stop request and a natural exit can
// never be handled out of order or in parallel with the final Wait.
//
// Whichever side loses the race is left running until this process
// exits: the losing observation goroutine is bounded by ctx
// cancellation, but a losing blocked stop.Read has no way to be
// interrupted without closing stop, which remains this handle's to
// close -- it is bounded instead by this process's own, imminent exit.
func awaitExitOrStop(id Identity, stop *os.File) string {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	exited := make(chan string, 1)
	go func() {
		for {
			done, err := ObserveChildExit(ctx, id.PID, id.StartTime)
			if done {
				exited <- "exited"
				return
			}
			if err != nil {
				exited <- "observation-failed"
				return
			}
		}
	}()

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		var buf [1]byte
		_, _ = stop.Read(buf[:])
	}()

	select {
	case outcome := <-exited:
		return outcome
	case <-stopped:
		return "stopped"
	}
}

// confirmOwnedGroup re-validates, right before signalling anything,
// that id's process is still safely owned by the dedicated launch
// parent that started it: a fully-gone PID or a start time that no
// longer matches (PID reuse) is ErrStaleIdentity, never signalled.
// Unlike DefaultLookup (built for StopIdentity), a waitable zombie
// counts as owned here: an agent that exited on its own is expected to
// already be exactly that.
//
// PID+StartTime prove identity, not that id.GroupID is still the
// *current* group: a live process can always setpgid itself. When
// live, a direct Getpgid proves it; skipped only for a zombie
// (observed to fail on Darwin), falling back to the Start-recorded
// GroupID == PID invariant that this package always establishes.
func confirmOwnedGroup(id Identity) error {
	if err := validateGroupID(id.GroupID); err != nil {
		return err
	}
	actualStart, err := readStartTime(id.PID)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return ErrStaleIdentity
		}
		return err
	}
	if actualStart != id.StartTime {
		return ErrStaleIdentity
	}
	zombie, zerr := isZombie(id.PID)
	if zerr != nil {
		return zerr
	}
	if zombie {
		if id.GroupID != id.PID {
			return ErrStaleIdentity
		}
		return nil
	}
	actualGroup, err := processGroupID(id.PID)
	if err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return ErrStaleIdentity
		}
		return err
	}
	if actualGroup != id.GroupID {
		return ErrStaleIdentity
	}
	return nil
}

// inconclusiveGroupSignalErr reports whether err from the SIGKILL send
// itself -- ESRCH, or EPERM (observed on Darwin for a real signal,
// unlike signal 0, aimed at a group holding only an already-confirmed-
// owned zombie) -- is proof of nothing either way, never of delivery.
func inconclusiveGroupSignalErr(err error) bool {
	return errors.Is(err, syscall.ESRCH) || errors.Is(err, syscall.EPERM)
}

// signalGroupFn is signalGroup, indirected so a test can simulate an
// inconclusive group-signal error, or prove a signal was never sent,
// without touching a real process.
var signalGroupFn = signalGroup

// cmdWaitFn is agent.Wait, indirected so a test can deterministically
// force boundedCmdWait's timeout branch instead of racing a near-zero
// timeout.
var cmdWaitFn = func(agent *exec.Cmd) error { return agent.Wait() }

// TestCleanupHoldFIFOEnv names the environment variable a test may set
// to activate the bounded cleanup-hold rendezvous. This constant alone
// is harmless and present in every build: it is never read by
// anything in this file, or anywhere outside the
// procs_test_cleanup_hold build tag's own file, which is what actually
// performs the os.Getenv read -- and that file is absent from every
// binary this module ships or that an ordinary gate run compiles.
// Exported only so a test-only executable and the test that builds it
// (possibly in another package) share one name.
const TestCleanupHoldFIFOEnv = "ONRISE_PROCS_TEST_CLEANUP_HOLD_FIFO"

// cleanupHoldHook, when non-nil, runs once ownership is confirmed and
// before the group is signalled. It is nil in every ordinary build: no
// file in this package ever sets it except one gated behind the
// procs_test_cleanup_hold build tag, which no production, release, or
// default `go build`/`go test` ever passes. This process therefore
// cannot be made to pause here by anything it reads from its own
// environment, in any binary that actually ships or that an ordinary
// gate run compiles -- the hold code is not merely inert, it is absent.
// A test that needs a genuine, bounded mid-cleanup rendezvous runs a
// separately built, test-only executable (never the module's own test
// binary) compiled with that tag instead.
var cleanupHoldHook func()

// boundedCmdWait performs the sole Wait on agent, bounded by timeout,
// never itself signalling it -- used when ownership could not be
// established and right after an authorized SIGKILL, which cannot
// guarantee an immediate exit (e.g. a process stuck in an
// uninterruptible sleep). A timeout leaves the spawned goroutine
// running until agent eventually exits; agent.Wait is safe to call
// only once, so no further Wait is attempted after this.
func boundedCmdWait(agent *exec.Cmd, timeout time.Duration) error {
	done := make(chan error, 1)
	wf := cmdWaitFn
	go func() { done <- wf(agent) }()
	select {
	case err := <-done:
		return err
	case <-time.After(timeout):
		return fmt.Errorf("%w: wait did not return within %s", ErrCleanupUncertain, timeout)
	}
}

// killAndConfirmAgent is the dedicated launch parent's single cleanup
// path for every outcome, including the agent having already exited on
// its own: confirmOwnedGroup re-validates ownership first (tolerating
// a waitable zombie leader), and on failure never signals, only the
// bounded, signal-free sole Wait. Once ownership holds, it sends the
// one final, authorized SIGKILL to the whole group -- catching any
// descendant left behind even when the leader itself already exited --
// then the sole Wait, bounded here too since SIGKILL cannot guarantee
// an immediate exit. An inconclusiveGroupSignalErr is never trusted
// either way: groupIsEmpty alone decides the outcome then, and the
// zombie-aware scan below never runs, since it requires SIGKILL to
// have actually reached every member.
func killAndConfirmAgent(agent *exec.Cmd, id Identity, timeout time.Duration) (waitErr, cleanupErr error) {
	if err := confirmOwnedGroup(id); err != nil {
		return boundedCmdWait(agent, timeout), err
	}

	if cleanupHoldHook != nil {
		cleanupHoldHook()
	}

	signalErr := signalGroupFn(id.GroupID, syscall.SIGKILL)
	if signalErr != nil && !inconclusiveGroupSignalErr(signalErr) {
		return boundedCmdWait(agent, timeout), signalErr
	}

	waitErr = boundedCmdWait(agent, timeout)
	var exitErr *exec.ExitError
	if waitErr != nil && !errors.As(waitErr, &exitErr) {
		return waitErr, fmt.Errorf("%w: leader wait after SIGKILL: %v", ErrCleanupUncertain, waitErr)
	}

	if signalErr != nil {
		if !groupIsEmpty(id.GroupID) {
			return waitErr, fmt.Errorf("%w: SIGKILL reported %v but the group is not confirmed empty", ErrCleanupUncertain, signalErr)
		}
		return waitErr, nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return waitErr, pollGroupEmptyNoDeadline(ctx, id.GroupID)
}

func cleanupErrString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
