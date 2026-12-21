package procs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// defaultProbeTimeout bounds how long Launch waits for the probe to exit
// before treating it as hung and failing closed.
const defaultProbeTimeout = 5 * time.Second

// defaultKillTimeout bounds the post-SIGKILL group-emptiness proof a
// Supervised performs during cleanup.
const defaultKillTimeout = 5 * time.Second

// ErrProbeTimedOut is returned by Launch when the probe does not exit
// within the configured probe timeout. The probe is force-killed; the
// agent is never started.
var ErrProbeTimedOut = errors.New("procs: probe did not exit within the probe timeout")

// ErrProbeUnverified is returned by Launch when the probe exited but its
// exit could not be confirmed clean (a non-zero exit, or a Wait error that
// is not an auto-reap signal). The agent is never started.
var ErrProbeUnverified = errors.New("procs: probe exit was not a verified clean exit")

// ErrProbeAutoReaped is returned by Launch when observing or waiting for
// the probe reports the uncertainty that this process's SIGCHLD/wait
// machinery cannot be trusted right now -- including the specific case
// where something already reaped the probe out from under this
// Supervisor's exclusive, non-reaping observation. The agent is never
// started: trusting the agent's lifecycle to the same machinery would be
// unsafe.
var ErrProbeAutoReaped = errors.New("procs: probe could not be exclusively observed and waited; this process's wait machinery is not trustworthy right now")

// Supervisor starts a short, trusted, bounded, self-terminating probe
// directly (never through an intermediate process), and starts the real
// agent -- in its own process group, with explicitly owned pipes for
// stdin/stdout/stderr -- only once that probe has proven, by exiting
// cleanly and being exclusively observed and reaped by this Supervisor
// alone, that this process's child-reaping machinery works as expected.
//
// # SIGCHLD and exclusive-wait invariants
//
// This type, and everything it calls, never calls signal.Ignore or
// signal.Reset for SIGCHLD (or any signal). SIGCHLD disposition is
// process-wide, not per-child: flipping it would silently convert every
// other child this process has started -- including ones this Supervisor
// never touched -- into an auto-reaped process that its real owner can no
// longer Wait on. The probe gate exists precisely to detect, without ever
// causing that failure mode itself, whether some OTHER part of this
// process has already done so (see ErrProbeAutoReaped).
//
// For every process this type starts, it is the only caller that is ever
// allowed to call Wait on that process's Handle. Both the probe and the
// agent are started with Start (never with os/exec's lower-level
// primitives, and never via exec.CommandContext, whose own goroutine-based
// Cancel/WaitDelay machinery would compete with this Supervisor's own
// control), so each is reaped only through Handle.Wait -- itself
// sync.Once-guarded against a second, concurrent reap of the same
// process. A caller that wants to check on the agent without taking over
// that sole-waiter responsibility must use WaitBounded, never Handle.Wait
// directly.
type Supervisor struct {
	// ProbeTimeout bounds how long Launch waits for the probe. Zero means
	// defaultProbeTimeout.
	ProbeTimeout time.Duration
	// KillTimeout bounds the post-SIGKILL group-emptiness proof a
	// Supervised performs during cleanup. Zero means defaultKillTimeout.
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
// gate passed. Stdin, Stdout and Stderr are this process's own,
// explicitly created pipe ends -- the opposite, child-side ends were
// already closed in this process immediately after the agent started, so
// the caller alone owns draining Stdout/Stderr and closing Stdin when
// done writing to it.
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
// reported separately and independently: a caller must not infer a clean
// agent exit from the absence of a CleanupErr, nor infer a failed cleanup
// from a non-nil ExitErr (an agent that exits with a non-zero status is a
// normal ExitErr, not a cleanup problem). When CleanupErr is non-nil and
// ExitState is nil, this Supervisor deliberately never signalled or
// reaped the agent (see killAndConfirm): the caller must treat the agent
// as actionable, unresolved state, not as stopped.
type RunOutcome struct {
	// Cause is "exited" (the agent exited on its own), "canceled" (the
	// context passed to Run was done), or "control-eof" (control reported
	// EOF or another read error).
	Cause string

	ExitState *os.ProcessState
	ExitErr   error

	CleanupErr error
}

// Launch starts probe directly, with Start, and verifies -- without
// reaping any other process and without changing this process's signal
// disposition -- that this Supervisor can exclusively observe and reap a
// direct child. Only once that succeeds does Launch start agent, also
// directly and also with Start (so it always gets its own process group,
// separate from both probe's and this process's own), with explicit,
// owned pipes wired to its stdin/stdout/stderr. If verification fails for
// any reason, agent is never started, and probe's group is force-killed
// and reaped before Launch returns.
func (s *Supervisor) Launch(probe, agent *exec.Cmd) (*Supervised, error) {
	ph, err := Start(probe)
	if err != nil {
		return nil, fmt.Errorf("procs: starting probe: %w", err)
	}

	if verifyErr := s.verifyProbe(ph); verifyErr != nil {
		forceKillAndReap(ph)
		return nil, verifyErr
	}

	sv, err := s.launchAgent(agent)
	if err != nil {
		return nil, err
	}
	return sv, nil
}

// verifyProbe requires a non-reaping observation of probe's exit,
// followed by exactly one, successful, sole Wait that confirms a clean
// (zero) exit, before Launch may trust probe's identity-checking and
// reaping machinery for the agent. Any timeout, non-zero exit, or sign
// that the probe was not exclusively waitable by this Supervisor alone
// (an auto-reap, or any other observation/wait uncertainty) fails closed.
func (s *Supervisor) verifyProbe(ph *Handle) error {
	id := ph.Identity()
	ctx, cancel := context.WithTimeout(context.Background(), s.probeTimeout())
	defer cancel()

	exited, obsErr := ObserveChildExit(ctx, id.PID, id.StartTime)
	if obsErr != nil {
		if errors.Is(obsErr, context.DeadlineExceeded) {
			return fmt.Errorf("%w: %v", ErrProbeTimedOut, obsErr)
		}
		// Every other observation error -- ESTALE (identity changed),
		// ECHILD/ESRCH/os.ErrNotExist (no longer this process's own
		// waitable child) -- means the probe's exit could not be
		// confirmed as exclusively this Supervisor's to observe. That
		// includes the auto-reap race the probe gate exists to catch, so
		// all of these are treated uniformly rather than guessed apart.
		return fmt.Errorf("%w: %v", ErrProbeAutoReaped, obsErr)
	}
	if !exited {
		return fmt.Errorf("%w: observation ended without exit and without error", ErrProbeUnverified)
	}

	// The sole Wait: reaps the probe exactly once. Safe even if the
	// failure paths below also call forceKillAndReap, which calls Wait
	// again -- Handle.Wait is sync.Once-guarded, so only this call ever
	// performs the real reap.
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

// forceKillAndReap kills every process in h's group and reaps the
// directly-started process, best-effort, for a probe this Supervisor
// itself just started and never handed to any caller. Errors are
// deliberately swallowed: the caller already has a verification failure
// to report, and a failed cleanup here must never replace or hide it.
func forceKillAndReap(h *Handle) {
	_ = signalGroup(h.Identity().GroupID, syscall.SIGKILL)
	_, _ = h.Wait()
}

// launchAgent wires explicit, owned *os.File pipes for agent's
// stdin/stdout/stderr -- never a plain io.Writer/io.Reader, which would
// make os/exec spawn its own internal copy goroutines -- starts agent
// with Start, and immediately closes this process's copies of the
// child-side pipe ends: the opposite ends are the caller's to drain
// (Stdout/Stderr) or write to (Stdin), and a lingering parent-side copy of
// the child's own end would stop the caller from ever observing EOF on
// its own peer. Every pipe end still open is closed on any failure path.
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
// on its own, ctx is done, or control reports EOF (or any other read
// error). These three are serialized through a single select so that
// only one path ever signals or reaps the agent -- never more than one,
// and never none. control may be nil, in which case Run only ever reacts
// to the agent exiting or to ctx.
//
// When the agent exited on its own, Run performs the sole Wait that reaps
// it. Otherwise Run hands off to killAndConfirm, which validates that the
// agent is still the same, live, self-led process this Supervisor
// started -- never signalling a stale or uncertain identity -- sends the
// one final, authorized SIGKILL to its whole group, performs the sole
// Wait, and only then proves the group empty, bounded by KillTimeout.
func (sv *Supervised) Run(ctx context.Context, control io.Reader) RunOutcome {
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

	select {
	case <-exitedCh:
		state, waitErr := sv.agent.Wait()
		return RunOutcome{Cause: "exited", ExitState: state, ExitErr: waitErr}
	case <-ctx.Done():
		kr := sv.killAndConfirm()
		return RunOutcome{Cause: "canceled", ExitState: kr.state, ExitErr: kr.waitErr, CleanupErr: kr.cleanupErr}
	case ctrlErr := <-controlDone:
		// Only that control ended matters here (EOF or any other read
		// error both mean "stop"), not which: RunOutcome reports cleanup
		// outcome separately from the reason Run stopped.
		_ = ctrlErr
		kr := sv.killAndConfirm()
		return RunOutcome{Cause: "control-eof", ExitState: kr.state, ExitErr: kr.waitErr, CleanupErr: kr.cleanupErr}
	}
}

// WaitBounded blocks for at most timeout for the agent to exit on its
// own, through a non-reaping observation only: it never signals the
// agent and never reaps it, so it never takes over the sole-waiter
// responsibility a concurrently running Run keeps. A caller that wants to
// bound how long it personally waits, without racing Run's own Wait,
// calls this instead of reaching for Handle.Wait.
func (sv *Supervised) WaitBounded(ctx context.Context, timeout time.Duration) (exited bool, err error) {
	wctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	id := sv.agent.Identity()
	return ObserveChildExit(wctx, id.PID, id.StartTime)
}

// killResult is killAndConfirm's result: state/waitErr are only ever
// populated when the agent was actually reaped by this call, which only
// happens once the final SIGKILL was actually authorized and sent.
type killResult struct {
	state      *os.ProcessState
	waitErr    error
	cleanupErr error
}

// killAndConfirm re-validates, immediately before signalling anything,
// that the agent is still the same, live, self-led process this
// Supervisor started: a group id that is never safe to signal (zero, one,
// or this process's own group), a PID that is no longer alive, a start
// time that no longer matches (PID reuse), or a live process that no
// longer leads its own recorded group, are all treated as stale or
// uncertain ownership and none of them is ever signalled. Only once that
// check passes does it send the one final, authorized SIGKILL to the
// whole group, then perform the sole Wait that reaps the directly-started
// agent, and only after that -- because groupIsEmptyAfterKill's
// zombie-aware scan is safe only once SIGKILL has actually reached every
// group member -- prove the group empty, bounded by killTimeout. If
// ownership could not be established, this never signals, never reaps
// (the agent may still be genuinely running), and returns a non-nil
// cleanupErr with a zero killResult.state: the caller must treat that as
// unresolved, actionable state, never as a stopped agent.
func (sv *Supervised) killAndConfirm() killResult {
	id := sv.agent.Identity()

	if err := validateGroupID(id.GroupID); err != nil {
		return killResult{cleanupErr: err}
	}
	live, err := DefaultLookup(id.PID)
	if errors.Is(err, ErrProcessNotFound) {
		return killResult{cleanupErr: ErrStaleIdentity}
	}
	if err != nil {
		return killResult{cleanupErr: err}
	}
	if live.StartTime != id.StartTime || live.GroupID != id.GroupID {
		return killResult{cleanupErr: ErrStaleIdentity}
	}

	if err := signalGroup(id.GroupID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return killResult{cleanupErr: err}
	}

	state, waitErr := sv.agent.Wait()

	ctx, cancel := context.WithTimeout(context.Background(), sv.killTimeout)
	defer cancel()
	cleanupErr := pollGroupEmptyNoDeadline(ctx, id.GroupID)

	return killResult{state: state, waitErr: waitErr, cleanupErr: cleanupErr}
}
