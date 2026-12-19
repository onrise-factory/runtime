// Package procs starts commands in their own process group and stops the
// whole group — including children a group member starts on its own —
// rather than only the one process it launched directly.
//
// Known limitation: a descendant that calls setsid(2) leaves the process
// group this package signals. Stop and StopIdentity still return
// successfully once the rest of the group is gone, but that detached
// descendant survives; this package does not walk /proc to find it.
package procs

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// defaultGrace is the grace period used when StopOptions.Grace is zero.
const defaultGrace = 10 * time.Second

// pollInterval is how often stopGroup polls for group emptiness.
const pollInterval = 20 * time.Millisecond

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
// once is safe. It also reaps the directly-started process (Wait).
func (h *Handle) Stop(ctx context.Context, opts StopOptions) error {
	// Reap the directly-started process as soon as it exits, concurrently
	// with the group-emptiness poll below: an un-reaped (zombie) process
	// is still a group member as far as kill(-pgid, 0) is concerned, so
	// without this the poll would never see the group as empty.
	go func() { _, _ = h.Wait() }()

	if err := stopGroup(ctx, h.identity.GroupID, opts); err != nil {
		return err
	}

	_, err := h.Wait()
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		return err
	}
	return nil
}

// stopGroup sends SIGTERM to the group led by pgid, waits for it to empty
// (polling with signal 0), then SIGKILL if it is still non-empty after
// grace, and keeps polling until it is empty or ctx is done.
func stopGroup(ctx context.Context, pgid int, opts StopOptions) error {
	grace := opts.Grace
	if grace == 0 {
		grace = defaultGrace
	}

	if err := signalGroup(pgid, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}

	empty, err := pollGroupEmpty(ctx, pgid, grace)
	if err != nil {
		return err
	}
	if empty {
		return nil
	}

	if err := signalGroup(pgid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}

	return pollGroupEmptyNoDeadline(ctx, pgid)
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
// SIGKILL, which resolves in low tens of milliseconds in practice.
func pollGroupEmptyNoDeadline(ctx context.Context, pgid int) error {
	for {
		if groupIsEmpty(pgid) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}
