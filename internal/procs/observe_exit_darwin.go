package procs

import (
	"context"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// childExitState checks an actual, still-waitable child of this process.
// A zombie cannot release its PID until reaped; a missing or changed process
// is uncertainty, not evidence of exit.
func childExitState(pid int, startTime int64) (bool, error) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return false, err
	}
	actual := int64(kp.Proc.P_starttime.Sec)*1_000_000 + int64(kp.Proc.P_starttime.Usec)
	if int(kp.Proc.P_pid) != pid || int(kp.Eproc.Ppid) != os.Getpid() || actual != startTime {
		return false, unix.ECHILD
	}
	return int(kp.Proc.P_stat) == darwinZombieState, nil
}

// ObserveChildExit observes a child with the start token captured at launch
// without reaping it. kqueue may reject an already-exited child; in that
// case a matching, unreaped zombie is the positive evidence instead.
func ObserveChildExit(ctx context.Context, pid int, startTime int64) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if pid <= 0 || startTime == 0 {
		return false, unix.EINVAL
	}
	exited, err := childExitState(pid, startTime)
	if err != nil || exited {
		return exited, err
	}
	kq, err := unix.Kqueue()
	if err != nil {
		return false, err
	}
	defer func() { _ = unix.Close(kq) }()
	var change unix.Kevent_t
	unix.SetKevent(&change, pid, unix.EVFILT_PROC, unix.EV_ADD|unix.EV_ENABLE)
	change.Fflags = unix.NOTE_EXIT
	var events [1]unix.Kevent_t
	register := func() (unix.Kevent_t, bool, error) {
		n, err := unix.Kevent(kq, []unix.Kevent_t{change}, events[:], &unix.Timespec{})
		return events[0], n != 0, err
	}
	wait := func() (unix.Kevent_t, bool, error) {
		timeout := unix.NsecToTimespec((10 * time.Millisecond).Nanoseconds())
		n, err := unix.Kevent(kq, nil, events[:], &timeout)
		return events[0], n != 0, err
	}
	return observeChildExitEvents(ctx, func() (bool, error) { return childExitState(pid, startTime) }, register, wait)
}

// An exit notification only prompts a fresh identity and zombie check. The
// child may still be live when the notification is delivered.
func observeChildExitEvents(
	ctx context.Context,
	state func() (bool, error),
	register func() (unix.Kevent_t, bool, error),
	wait func() (unix.Kevent_t, bool, error),
) (bool, error) {
	checkEvent := func(event unix.Kevent_t) (bool, error) {
		if event.Flags&unix.EV_ERROR != 0 {
			if event.Data != int64(unix.ESRCH) {
				return false, unix.EIO
			}
		} else if event.Filter != unix.EVFILT_PROC || event.Fflags&unix.NOTE_EXIT == 0 {
			return false, unix.EINVAL
		}
		return state()
	}
	event, hasEvent, err := register()
	if err != nil {
		return false, err
	}
	if hasEvent {
		exited, err := checkEvent(event)
		if err != nil || exited {
			return exited, err
		}
	}
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		event, hasEvent, err = wait()
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return false, err
		}
		if hasEvent {
			exited, err := checkEvent(event)
			if err != nil || exited {
				return exited, err
			}
			// A persistent NOTE_EXIT or ESRCH event must not cause a spin.
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-time.After(10 * time.Millisecond):
			}
			continue
		}
		exited, err := state()
		if err != nil || exited {
			return exited, err
		}
	}
}
