// Package procs starts commands in their own process group and stops the
// whole group — including children a group member starts on its own —
// rather than only the one process it launched directly.
//
// Known limitation, Start/Stop/StopIdentity only: a descendant that calls
// setsid(2) leaves the process group this package signals. Stop and
// StopIdentity still return successfully once the rest of the group is
// gone, but that detached descendant survives; this path does not walk
// /proc to find it. The dedicated launch parent behind Launch/LaunchFenced
// does not share this limitation on Linux: it registers itself as a child
// subreaper (becomeChildSubreaper) before starting anything, so a
// setsid'd descendant reparents to it, not to PID 1, once its own
// immediate parent dies; killAndConfirmAgent's reapAdoptedDescendants
// cleans those up too. Darwin has no subreaper equivalent, so the launch
// parent keeps this same limitation there.
package procs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// defaultGrace is the grace period used when StopOptions.Grace is zero.
const defaultGrace = 10 * time.Second

// killConfirmLimit is killConfirmTimeout's default.
const killConfirmLimit = 5 * time.Second

// killConfirmTimeout bounds confirmGroupEmptyAfterDeniedKill regardless of
// its ctx argument's own deadline -- the same budget lifecycle.go's
// waitLimit gives killAndConfirmAgent for its analogous post-SIGKILL
// confirmation. Without this, a caller supplying a context with no
// deadline of its own (several call sites pass context.Background())
// could otherwise block here forever on a group this process can never
// successfully signal. A var, like launchProbeTimeout, so a test can
// shrink or grow it instead of waiting out the real default.
var killConfirmTimeout = killConfirmLimit

// pollInterval is how often stopGroup polls for group emptiness.
const pollInterval = 20 * time.Millisecond

// ErrUnsafeGroup is returned instead of signalling a group id that is not
// safe to signal: zero, one, or the caller's own process group. Loaded
// Identity data (e.g. a zeroed or corrupted record) must never be allowed
// to turn into a signal aimed at the caller's own process group or at
// every process on the system.
var ErrUnsafeGroup = errors.New("procs: refusing to signal an invalid or this process's own group")

// Identity identifies a process group this package started, in a form that
// survives a save/reload across a restart without relying on PID alone —
// PIDs are reused by the OS. StartTime is an opaque per-OS token: equal
// only to a later read of the same, still-running PID on the same OS
// build; never compare it across machines or OSes, and never treat it as
// wall-clock time.
type Identity struct {
	PID       int   `json:"pid"`
	StartTime int64 `json:"start_time"`
	GroupID   int   `json:"group_id"` // equals PID: the group leader started it
}

// StopOptions configures Handle.Stop and StopIdentity.
type StopOptions struct {
	// Grace is how long to wait after SIGTERM before sending SIGKILL.
	// Zero means defaultGrace.
	Grace time.Duration
}

// Handle is a command started in its own process group.
type Handle struct {
	cmd      *exec.Cmd
	identity Identity

	waitOnce sync.Once
	waitErr  error
	state    *os.ProcessState

	stopOnce sync.Once
	stopErr  error
}

// Start starts cmd in a new process group (cmd.SysProcAttr.Setpgid = true)
// and returns a Handle carrying its Identity. The process group ID equals
// the started process's own PID.
func Start(cmd *exec.Cmd) (*Handle, error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true

	if err := cmd.Start(); err != nil {
		return nil, err
	}

	pid := cmd.Process.Pid
	startTime, err := readStartTime(pid)
	if err != nil {
		// The process is already running in its own group; without a
		// recorded Identity there is no way to track or stop it later, so
		// clean it up now instead of leaking it. This is an internal
		// invariant, not the graceful-shutdown path Stop offers callers,
		// so go straight to SIGKILL rather than waiting out a grace
		// period for a process we never handed back to the caller.
		_ = signalGroup(pid, syscall.SIGKILL)
		// Reap concurrently with the poll below: an un-reaped (zombie)
		// process still answers kill(-pgid, 0) successfully, so without
		// this the loop would never see the group as empty.
		reaped := make(chan struct{})
		go func() {
			_, _ = cmd.Process.Wait()
			close(reaped)
		}()
		deadline := time.Now().Add(5 * time.Second)
		for !groupIsEmptyAfterKill(pid) && time.Now().Before(deadline) {
			time.Sleep(pollInterval)
		}
		<-reaped
		return nil, err
	}

	return &Handle{
		cmd: cmd,
		identity: Identity{
			PID:       pid,
			StartTime: startTime,
			GroupID:   pid,
		},
	}, nil
}

// Identity returns the Identity Start recorded for h, suitable for
// SaveIdentities.
func (h *Handle) Identity() Identity {
	return h.identity
}

// IsAlive reports whether pid is a live, running process, treating a
// zombie (already exited, only waiting for whoever is now its parent to
// reap it) as not alive -- the same distinction groupIsEmptyAfterKill
// draws. Only a definite not-exist result, or a confirmed zombie, counts
// as not alive: a pid that exists but could not be read for some other
// reason (a hidepid policy, a permission error) is conservatively
// reported as alive, the same rule groupMembersAllZombieOrGone applies to
// an unreadable group member, so that a caller never concludes a process
// is gone when it simply could not be read.
//
// kill(pid, 0) is checked first, ahead of isZombie, specifically because
// isZombie's not-exist signal is not reliable on every platform: on
// Darwin, isZombieDarwin's sysctl(kern.proc.pid) can return a plain I/O
// error (EIO), not a recognizable not-exist error, for a pid that has
// already been fully reaped, which would otherwise make the conservative
// fallback below wrongly report it as still alive. kill(pid, 0)
// returning ESRCH is a reliable not-exist signal on every platform this
// package supports, so it settles the common case -- the process is
// well and truly gone -- before isZombie's own, less uniform error
// reporting is ever consulted.
//
// Unlike groupMembersAllZombieOrGone, this does not need the
// procListingIsComplete fallback: it reads one already-known pid's own
// /proc/<pid>/stat directly, rather than listing /proc to discover which
// pids exist. hidepid=2's extra restriction, beyond hidepid=1's
// permission denial on a read, is that it omits other users' entries
// from the directory listing itself (getdents(2)) -- it does not change
// what a direct, already-addressed read of a known pid returns, which
// stays governed by ordinary read permissions and is already handled by
// treating anything but a definite not-exist result as alive.
func IsAlive(pid int) bool {
	if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		return false
	}
	zombie, err := isZombie(pid)
	if err != nil {
		return !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ESRCH)
	}
	return !zombie
}

// Wait reaps the directly-started process for a Handle that was allowed to
// exit on its own, without going through Stop.
func (h *Handle) Wait() (*os.ProcessState, error) {
	h.waitOnce.Do(func() {
		h.waitErr = h.cmd.Wait()
		h.state = h.cmd.ProcessState
	})
	return h.state, h.waitErr
}

// Stop signals every process remaining in the handle's group: SIGTERM, then
// SIGKILL after opts.Grace (default 10s) if any member is still alive. It
// returns once the group is empty, or ctx is done. Calling Stop more than
// once is safe: only the first call ever signals anything or spawns the
// reaper goroutine that reaps the directly-started process; later calls
// return the first call's cached result.
func (h *Handle) Stop(ctx context.Context, opts StopOptions) error {
	h.stopOnce.Do(func() {
		h.stopErr = h.stopLocked(ctx, opts)
	})
	return h.stopErr
}

func (h *Handle) stopLocked(ctx context.Context, opts StopOptions) error {
	// Reap the directly-started process as soon as it exits, concurrently
	// with the group-emptiness poll below: an un-reaped (zombie) process
	// is still a group member as far as kill(-pgid, 0) is concerned, so
	// without this the poll would never see the group as empty.
	waitDone := make(chan struct{})
	go func() {
		_, _ = h.Wait()
		close(waitDone)
	}()

	err := stopGroup(ctx, h.identity.GroupID, opts)
	if err != nil {
		if ctx.Err() != nil {
			// The caller's own ctx ended while a group member was still
			// alive, or unconfirmed empty after a denied SIGKILL: force
			// it down so Stop does not return leaving the group, or the
			// reaper above, running. This last-resort send goes through
			// signalGroupFn, the same indirection stopGroup's own sends
			// use, so nothing Stop can do to the real process ever
			// bypasses a caller's mock of every signal path; its error
			// is never silently discarded, exactly like the sends in
			// stopGroup.
			//
			// This wait is itself bounded by killConfirmTimeout: if the
			// leader is still genuinely alive and this is a real,
			// persistent permission denial rather than the transient
			// Darwin zombie-timing quirk the rest of this package
			// tolerates, waiting here without a bound would defeat the
			// caller's own deadline entirely -- the one guarantee
			// ctx.Err() having already fired is supposed to give back.
			killErr := signalGroupFn(h.identity.GroupID, syscall.SIGKILL)
			select {
			case <-waitDone:
			case <-time.After(killConfirmTimeout):
				return errors.Join(err, cleanupUncertainAfterForcedKill(killErr))
			}
		}
		return err
	}

	<-waitDone
	var exitErr *exec.ExitError
	if h.waitErr != nil && !errors.As(h.waitErr, &exitErr) {
		return h.waitErr
	}
	return nil
}

// cleanupUncertainAfterForcedKill reports that stopLocked's own
// last-resort SIGKILL could not be confirmed to have reaped the leader
// within killConfirmTimeout: the directly-started process may still be
// alive, so this is never success and never silently dropped. It wraps
// ErrCleanupUncertain -- the same sentinel lifecycle.go's
// killAndConfirmAgent already uses for an unconfirmed cleanup -- and, if
// the forced send itself reported an error, that error too with %w, so a
// caller can still detect, for example, syscall.EPERM with errors.Is.
func cleanupUncertainAfterForcedKill(killErr error) error {
	if killErr == nil {
		return ErrCleanupUncertain
	}
	return fmt.Errorf("%w: forced SIGKILL reported %w", ErrCleanupUncertain, killErr)
}

// validateGroupID refuses a group id that is not safe to signal: zero,
// one, or the caller's own process group. kill(-0, sig) and kill(-1, sig)
// signal far more than one group, and a group id equal to the caller's own
// process group would make the caller signal itself.
func validateGroupID(pgid int) error {
	if pgid <= 1 {
		return fmt.Errorf("%w: group id %d", ErrUnsafeGroup, pgid)
	}
	own, err := ownProcessGroup()
	if err != nil {
		return err
	}
	if pgid == own {
		return fmt.Errorf("%w: group id %d is this process's own group", ErrUnsafeGroup, pgid)
	}
	return nil
}

// stopGroup sends SIGTERM to the group led by pgid, waits for it to empty
// (polling with signal 0), then SIGKILL if it is still non-empty after
// grace, and keeps polling until it is empty or ctx is done.
//
// Either send's error is checked with inconclusiveGroupSignalErr, the same
// test killAndConfirmAgent (lifecycle.go) already applies to its own
// SIGKILL send: ESRCH, or EPERM for a real signal aimed at a group holding
// only an already-exited, unreaped zombie leader (observed on Darwin).
// Neither is proof the signal was, or was not, delivered to every member,
// so neither short-circuits Stop; the emptiness probes decide, and never
// trust an EPERM from their own signal-0 check as proof of emptiness
// either.
func stopGroup(ctx context.Context, pgid int, opts StopOptions) error {
	if err := validateGroupID(pgid); err != nil {
		return err
	}

	grace := opts.Grace
	if grace == 0 {
		grace = defaultGrace
	}

	if err := signalGroupFn(pgid, syscall.SIGTERM); err != nil && !inconclusiveGroupSignalErr(err) {
		return err
	}

	empty, err := pollGroupEmpty(ctx, pgid, grace)
	if err != nil {
		return err
	}
	if empty {
		return nil
	}

	killErr := signalGroupFn(pgid, syscall.SIGKILL)
	if killErr != nil && !inconclusiveGroupSignalErr(killErr) {
		return killErr
	}
	if killErr == nil {
		return pollGroupEmptyNoDeadline(ctx, pgid)
	}
	return confirmGroupEmptyAfterDeniedKill(ctx, pgid, killErr)
}

// confirmGroupEmptyAfterDeniedKill is reached only when the SIGKILL send
// itself returned ESRCH or EPERM: its delivery to every group member is
// not confirmed, so groupIsEmptyAfterKill's zombie-aware scan -- safe
// only once a real SIGKILL is known to have reached the whole group
// atomically (see its own comment, and group_darwin.go's) -- cannot be
// trusted here; a live member this process still cannot touch could just
// as easily fork a new child the scan would miss. This polls only the
// strict, zombie-blind groupIsEmpty check instead, which fails closed
// (reports not empty) on a live, unknown, or still-signal-0-able
// (including zombie) group, bounded by killConfirmTimeout regardless of
// ctx's own deadline so a caller with no deadline of its own (e.g.
// context.Background()) can never hang here forever on a group this
// process genuinely cannot empty.
//
// killErr is preserved with %w in the returned error so a caller can
// still detect, for example, syscall.EPERM with errors.Is -- except when
// ctx's own deadline is what actually ended the wait, in which case
// ctx.Err() is returned unwrapped, exactly like every other ctx-bounded
// poll in this package: a caller's own, tighter deadline is never
// overridden or outlasted by this function's internal budget.
func confirmGroupEmptyAfterDeniedKill(ctx context.Context, pgid int, killErr error) error {
	confirmCtx, cancel := context.WithTimeout(ctx, killConfirmTimeout)
	defer cancel()
	for {
		if groupIsEmpty(pgid) {
			return nil
		}
		select {
		case <-confirmCtx.Done():
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("procs: group %d not confirmed empty after SIGKILL: %w", pgid, killErr)
		case <-time.After(pollInterval):
		}
	}
}

// pollGroupEmpty polls for up to timeout, returning (true, nil) as soon as
// the group empties, or (false, nil) if timeout elapses first.
func pollGroupEmpty(ctx context.Context, pgid int, timeout time.Duration) (bool, error) {
	deadline := time.Now().Add(timeout)
	for {
		if groupIsEmpty(pgid) {
			return true, nil
		}
		if !time.Now().Before(deadline) {
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

// pollGroupEmptyNoDeadline polls with no timeout other than ctx. Used after
// SIGKILL, which resolves in low tens of milliseconds in practice. It uses
// groupIsEmptyAfterKill, not groupIsEmpty: SIGKILL has already been sent to
// the whole group by the time this is called, which is what makes the
// zombie-aware scan that function does safe (see its comment).
func pollGroupEmptyNoDeadline(ctx context.Context, pgid int) error {
	for {
		if groupIsEmptyAfterKill(pgid) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}
