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
	n, err := unix.Kevent(kq, []unix.Kevent_t{change}, events[:], &unix.Timespec{})
	if err != nil {
		return false, err
	}
	if n != 0 && events[0].Flags&unix.EV_ERROR != 0 {
		// ESRCH is common when the child exits between inspection and
		// registration. Only a matching waitable zombie settles that race.
		if events[0].Data == int64(unix.ESRCH) {
			return childExitState(pid, startTime)
		}
		return false, unix.EIO
	}
	if n != 0 {
		return observedChildEvent(events[0], pid, startTime)
	}
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		timeout := unix.NsecToTimespec((10 * time.Millisecond).Nanoseconds())
		n, err = unix.Kevent(kq, nil, events[:], &timeout)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return false, err
		}
		if n != 0 {
			return observedChildEvent(events[0], pid, startTime)
		}
		exited, err = childExitState(pid, startTime)
		if err != nil || exited {
			return exited, err
		}
	}
}

func observedChildEvent(event unix.Kevent_t, pid int, startTime int64) (bool, error) {
	if event.Flags&unix.EV_ERROR != 0 {
		if event.Data == int64(unix.ESRCH) {
			return childExitState(pid, startTime)
		}
		return false, unix.EIO
	}
	if event.Filter != unix.EVFILT_PROC || event.Fflags&unix.NOTE_EXIT == 0 {
		return false, unix.EINVAL
	}
	return childExitState(pid, startTime)
}
