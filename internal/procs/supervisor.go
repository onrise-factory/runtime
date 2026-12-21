package procs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// defaultProbeTimeout bounds how long Launch waits for the probe before
// treating it as hung and failing closed.
const defaultProbeTimeout = 5 * time.Second

// defaultKillTimeout bounds cleanup's post-SIGKILL Wait and proof.
const defaultKillTimeout = 5 * time.Second

// ErrProbeTimedOut is returned by Launch when the probe does not exit
// within the configured timeout. It is never signalled (see Launch); the
// agent is never started.
var ErrProbeTimedOut = errors.New("procs: probe did not exit within the probe timeout")

// ErrProbeUnverified is returned by Launch when the probe exited but its
// exit could not be confirmed clean. The agent is never started.
var ErrProbeUnverified = errors.New("procs: probe exit was not a verified clean exit")

// ErrProbeAutoReaped is returned by Launch when observing or waiting for
// the probe reports that this process's SIGCHLD/wait machinery cannot be
// trusted right now -- including something already reaping the probe
// out from under this Supervisor's exclusive observation. The agent is
// never started: trusting its lifecycle to the same machinery would be
// unsafe.
var ErrProbeAutoReaped = errors.New("procs: probe could not be exclusively observed and waited; this process's wait machinery is not trustworthy right now")

// ErrCleanupUncertain wraps CleanupErr when killAndConfirm cannot
// confirm the group ended up empty: a bounded Wait that timed out or
// failed unexpectedly after SIGKILL, or an inconclusive SIGKILL send
// that groupIsEmpty then failed to confirm as genuine absence.
// Unresolved, actionable state -- never proof the group is gone.
var ErrCleanupUncertain = errors.New("procs: cleanup outcome is uncertain")

// Supervisor starts a short, trusted, bounded, self-terminating probe
// directly (never through an intermediate process), and starts the real
// agent -- in its own process group, with explicitly owned pipes for
// stdin/stdout/stderr -- only once that probe has proven, by exiting
// cleanly and being exclusively observed and reaped by this Supervisor
// alone, that this process's child-reaping machinery works as expected.
//
// # SIGCHLD and exclusive-wait invariants
//
// Neither this type nor anything it calls ever calls signal.Ignore or
// signal.Reset for SIGCHLD: that disposition is process-wide, not
// per-child, and flipping it would silently auto-reap every other child
// too -- the probe gate exists only to detect that, not cause it (see
// ErrProbeAutoReaped). For every process Supervisor starts, it is the
// only caller ever allowed to Wait on that process's Handle
// (sync.Once-guarded against a second, concurrent reap), and neither
// probe nor agent is ever started via exec.CommandContext, whose own
// Cancel/WaitDelay goroutines would compete with that control. A caller
// checking on the agent without taking over sole-waiter responsibility
// uses WaitBounded, never Handle.Wait directly.
type Supervisor struct {
	// ProbeTimeout bounds how long Launch waits for the probe. Zero
	// means defaultProbeTimeout.
	ProbeTimeout time.Duration
	// KillTimeout bounds cleanup's post-SIGKILL Wait and group-emptiness
	// proof. Zero means defaultKillTimeout.
	KillTimeout time.Duration
}

func (s *Supervisor) probeTimeout() time.Duration {
	if s.ProbeTimeout > 0 {
		return s.ProbeTimeout
	}
	return defaultProbeTimeout
}

func (s *Supervisor) killTimeout() time.Duration {
	if s.KillTimeout > 0 {
		return s.KillTimeout
	}
	return defaultKillTimeout
}

// Supervised is an agent started by Supervisor.Launch after its probe
// gate passed. Stdin, Stdout and Stderr are this process's own pipe
// ends -- the child-side ends were already closed here, so the caller
// alone owns draining Stdout/Stderr and closing Stdin when done.
type Supervised struct {
	agent *Handle

	Stdin  *os.File
	Stdout *os.File
	Stderr *os.File

	killTimeout time.Duration
}

// Identity returns the agent's Identity, as recorded by Start.
func (sv *Supervised) Identity() Identity { return sv.agent.Identity() }

// RunOutcome is Run's result. ExitState/ExitErr and CleanupErr are
// reported separately: a caller must not infer a clean exit from a nil
// CleanupErr, nor a failed cleanup from a non-nil ExitErr (a non-zero
// exit is normal). When CleanupErr is non-nil and ExitState is nil, this
// Supervisor deliberately never signalled or reaped the agent (see
// killAndConfirm): treat it as actionable, unresolved state.
type RunOutcome struct {
	// Cause is "exited", "canceled" (ctx was done), or "control-eof"
	// (control reported EOF or another read error).
	Cause string

	ExitState *os.ProcessState
	ExitErr   error

	CleanupErr error
}

// Launch starts probe directly, with Start, and verifies -- without
// reaping any other process or changing this process's signal
// disposition -- that this Supervisor can exclusively observe and reap
// a direct child. Only then does Launch start agent, also directly,
// its own process group, with explicit, owned pipes wired to its
// stdin/stdout/stderr. If verification fails, agent is never started.
//
// Launch never sends probe any signal: it is trusted to be
// self-terminating on its own, and a failed verification means
// identity could not be established as still safely probe's own to
// signal -- exactly when a signal could instead hit an unrelated
// process whose PID has reused probe's. Launch only ever performs the
// one, sole, bounded Wait reaping it was always going to require.
func (s *Supervisor) Launch(probe, agent *exec.Cmd) (*Supervised, error) {
	ph, err := Start(probe)
	if err != nil {
		return nil, fmt.Errorf("procs: starting probe: %w", err)
	}

	if verifyErr := s.verifyProbe(ph); verifyErr != nil {
		_, _ = boundedWait(ph, s.killTimeout())
		return nil, verifyErr
	}

	sv, err := s.launchAgent(agent)
	if err != nil {
		return nil, err
	}
	return sv, nil
}

// verifyProbe requires a non-reaping observation of probe's exit, then
// exactly one, successful, sole Wait confirming a clean (zero) exit,
// before Launch may trust the agent to this process's reaping machinery.
// Any timeout, non-zero exit, or sign the probe was not exclusively
// waitable by this Supervisor alone fails closed.
func (s *Supervisor) verifyProbe(ph *Handle) error {
	id := ph.Identity()
	ctx, cancel := context.WithTimeout(context.Background(), s.probeTimeout())
	defer cancel()

	exited, obsErr := ObserveChildExit(ctx, id.PID, id.StartTime)
	if obsErr != nil {
		if errors.Is(obsErr, context.DeadlineExceeded) {
			return fmt.Errorf("%w: %v", ErrProbeTimedOut, obsErr)
		}
		// ESTALE/ECHILD/ESRCH/os.ErrNotExist all mean the exit could not
		// be confirmed exclusively this Supervisor's to observe --
		// including the auto-reap race this gate exists to catch.
		return fmt.Errorf("%w: %v", ErrProbeAutoReaped, obsErr)
	}
	if !exited {
		return fmt.Errorf("%w: observation ended without exit and without error", ErrProbeUnverified)
	}

	// Reaps the probe exactly once: safe even though Launch's cleanup
	// also Waits again on failure -- Handle.Wait is sync.Once-guarded.
	state, waitErr := ph.Wait()
	if waitErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) {
			if errors.Is(waitErr, syscall.ECHILD) {
				return fmt.Errorf("%w: %v", ErrProbeAutoReaped, waitErr)
			}
			return fmt.Errorf("%w: %v", ErrProbeUnverified, waitErr)
		}
	}
	if state == nil || !state.Success() {
		return fmt.Errorf("%w: probe exited with %v", ErrProbeUnverified, state)
	}
	return nil
}

// boundedWait performs the sole Wait on h, bounded by timeout, never
// itself sending h any signal -- used when ownership could not be
// established and right after an authorized SIGKILL, which cannot
// guarantee an immediate exit (e.g. a process stuck in an
// uninterruptible sleep). Handle.Wait's sync.Once guard makes a later
// call safe without this becoming a second, competing waiter.
func boundedWait(h *Handle, timeout time.Duration) (*os.ProcessState, error) {
	type result struct {
		state *os.ProcessState
		err   error
	}
	done := make(chan result, 1)
	go func() {
		state, err := h.Wait()
		done <- result{state, err}
	}()
	select {
	case r := <-done:
		return r.state, r.err
	case <-time.After(timeout):
		return nil, context.DeadlineExceeded
	}
}

// launchAgent wires explicit, owned *os.File pipes for agent's
// stdin/stdout/stderr -- never a plain io.Writer/io.Reader, which would
// make os/exec spawn its own internal copy goroutines -- starts agent
// with Start, and immediately closes this process's copies of the
// child-side ends: a lingering parent-side copy would stop the caller,
// who owns the opposite ends, from ever observing EOF. Every pipe end
// still open is closed on any failure path.
func (s *Supervisor) launchAgent(agent *exec.Cmd) (sv *Supervised, err error) {
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("procs: creating agent stdin pipe: %w", err)
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		closeFiles(stdinR, stdinW)
		return nil, fmt.Errorf("procs: creating agent stdout pipe: %w", err)
	}
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		closeFiles(stdinR, stdinW, stdoutR, stdoutW)
		return nil, fmt.Errorf("procs: creating agent stderr pipe: %w", err)
	}

	agent.Stdin = stdinR
	agent.Stdout = stdoutW
	agent.Stderr = stderrW

	h, startErr := Start(agent)
	// Whether Start succeeded or failed, this process's copies of the
	// child-side ends must never stay open past this point.
	closeFiles(stdinR, stdoutW, stderrW)
	if startErr != nil {
		closeFiles(stdinW, stdoutR, stderrR)
		return nil, fmt.Errorf("procs: starting agent: %w", startErr)
	}

	return &Supervised{
		agent:       h,
		Stdin:       stdinW,
		Stdout:      stdoutR,
		Stderr:      stderrR,
		killTimeout: s.killTimeout(),
	}, nil
}

func closeFiles(files ...*os.File) {
	for _, f := range files {
		if f != nil {
			_ = f.Close()
		}
	}
}

// Run blocks until exactly one of three events happens: the agent exits
// on its own, ctx is done, or control reports EOF or another read
// error. A single select serializes them -- never more than one, never
// none. control may be nil, in which case Run only reacts to the agent
// exiting or to ctx.
//
// Whichever wins, Run hands off to the same killAndConfirm: a leader
// that already exited naturally can still leave a living descendant
// behind (the exact survivor scenario this type exists to close), so an
// on-its-own exit gets the identical treatment as a cancellation,
// tolerating the leader already being a waitable zombie.
//
// If control is non-nil and some other event won, Run clears its read
// deadline to a moment already past before returning, unblocking its
// reader goroutine without closing control itself (the caller owns it).
func (sv *Supervised) Run(ctx context.Context, control *os.File) RunOutcome {
	observeCtx, cancelObserve := context.WithCancel(ctx)
	defer cancelObserve()

	id := sv.agent.Identity()
	exitedCh := make(chan struct{})
	go func() {
		defer close(exitedCh)
		for {
			exited, err := ObserveChildExit(observeCtx, id.PID, id.StartTime)
			if exited || err != nil {
				return
			}
		}
	}()

	var controlDone chan error
	if control != nil {
		controlDone = make(chan error, 1)
		go func() {
			buf := make([]byte, 256)
			for {
				if _, err := control.Read(buf); err != nil {
					controlDone <- err
					return
				}
			}
		}()
	}

	var cause string
	select {
	case <-exitedCh:
		cause = "exited"
	case <-ctx.Done():
		cause = "canceled"
	case ctrlErr := <-controlDone:
		// Only that control ended matters, not why (EOF or any other
		// read error both mean "stop").
		_ = ctrlErr
		cause = "control-eof"
	}

	if control != nil && cause != "control-eof" {
		_ = control.SetReadDeadline(time.Now())
	}

	kr := sv.killAndConfirm()
	return RunOutcome{Cause: cause, ExitState: kr.state, ExitErr: kr.waitErr, CleanupErr: kr.cleanupErr}
}

// WaitBounded blocks for at most timeout for the agent to exit, through
// a non-reaping observation only: it never signals or reaps, so it
// never takes over the sole-waiter responsibility a concurrently
// running Run keeps. Use this instead of Handle.Wait to check without
// racing Run's own Wait.
func (sv *Supervised) WaitBounded(ctx context.Context, timeout time.Duration) (exited bool, err error) {
	wctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	id := sv.agent.Identity()
	return ObserveChildExit(wctx, id.PID, id.StartTime)
}

// killResult is killAndConfirm's result.
type killResult struct {
	state      *os.ProcessState
	waitErr    error
	cleanupErr error
}

// confirmOwnedGroup re-validates, immediately before signalling
// anything, that id's process is still safely this Supervisor's own:
// an unsafe group id, a fully-gone PID (kill(pid,0)==ESRCH; a waitable
// zombie still answers that successfully), a start time that no longer
// matches (PID reuse), or GroupID != PID are all ErrStaleIdentity,
// never signalled. GroupID is checked structurally, in-memory, never
// via a live Getpgid: on Darwin, Getpgid on a not-yet-reaped zombie has
// been observed to fail, the one live syscall here no other call site
// in this package ever exercises against a confirmed zombie (defaultLookup
// always short-circuits via isZombie first) -- GroupID is always
// recorded equal to PID by Start, and nothing else ever retargets a
// process this Supervisor holds the sole live Handle for, so the PID
// and start time checks above already prove it.
//
// Unlike DefaultLookup (built for StopIdentity, where a zombie might as
// well not exist), a waitable zombie counts as owned here: by the time
// killAndConfirm calls this for an agent that exited on its own, the
// leader is expected to already be exactly that, and a zombie's start
// time does not change until it is reaped.
func confirmOwnedGroup(id Identity) error {
	if err := validateGroupID(id.GroupID); err != nil {
		return err
	}
	if errors.Is(syscall.Kill(id.PID, 0), syscall.ESRCH) {
		return ErrStaleIdentity
	}
	actualStart, err := readStartTime(id.PID)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return ErrStaleIdentity
		}
		return err
	}
	if actualStart != id.StartTime || id.GroupID != id.PID {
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
// inconclusive group-signal error without touching a real process.
var signalGroupFn = signalGroup

// killAndConfirm is Run's single cleanup path for every outcome,
// including the agent having already exited on its own: confirmOwnedGroup
// re-validates ownership first (tolerating a waitable zombie leader),
// and on failure never signals, only the bounded, signal-free sole
// Wait. Once ownership holds, it sends the one final, authorized
// SIGKILL to the whole group -- catching any descendant left behind
// even when the leader itself already exited -- then the sole Wait,
// bounded here too since SIGKILL cannot guarantee an immediate exit; a
// timeout or any wait error besides a normal exit is
// ErrCleanupUncertain, never silently treated as reaped. An
// inconclusiveGroupSignalErr is never trusted either way: groupIsEmpty
// alone decides the outcome then, and the zombie-aware scan below never
// runs, since it requires SIGKILL to have actually reached every member.

func (sv *Supervised) killAndConfirm() killResult {
	id := sv.agent.Identity()

	if err := confirmOwnedGroup(id); err != nil {
		state, waitErr := boundedWait(sv.agent, sv.killTimeout)
		return killResult{state: state, waitErr: waitErr, cleanupErr: err}
	}

	signalErr := signalGroupFn(id.GroupID, syscall.SIGKILL)
	if signalErr != nil && !inconclusiveGroupSignalErr(signalErr) {
		state, waitErr := boundedWait(sv.agent, sv.killTimeout)
		return killResult{state: state, waitErr: waitErr, cleanupErr: signalErr}
	}

	state, waitErr := boundedWait(sv.agent, sv.killTimeout)
	if waitErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) {
			return killResult{state: state, waitErr: waitErr, cleanupErr: fmt.Errorf("%w: leader wait after SIGKILL: %v", ErrCleanupUncertain, waitErr)}
		}
	}

	if signalErr != nil {
		if !groupIsEmpty(id.GroupID) {
			return killResult{state: state, waitErr: waitErr, cleanupErr: fmt.Errorf("%w: SIGKILL reported %v but the group is not confirmed empty", ErrCleanupUncertain, signalErr)}
		}
		return killResult{state: state, waitErr: waitErr}
	}

	ctx, cancel := context.WithTimeout(context.Background(), sv.killTimeout)
	defer cancel()
	pollErr := pollGroupEmptyNoDeadline(ctx, id.GroupID)

	return killResult{state: state, waitErr: waitErr, cleanupErr: pollErr}
}
