package procs

import (
	"context"
	"time"

	"golang.org/x/sys/unix"
)

// ObserveChildExit observes NOTE_EXIT without waiting on or reaping the child.
// A failed or missed registration is uncertainty, never exit evidence.
func ObserveChildExit(ctx context.Context, pid int) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if pid <= 0 {
		return false, unix.EINVAL
	}
	kq, err := unix.Kqueue()
	if err != nil {
		return false, err
	}
	defer unix.Close(kq)
	var change unix.Kevent_t
	unix.SetKevent(&change, pid, unix.EVFILT_PROC, unix.EV_ADD|unix.EV_ENABLE)
	change.Fflags = unix.NOTE_EXIT
	var events [1]unix.Kevent_t
	n, err := unix.Kevent(kq, []unix.Kevent_t{change}, events[:], &unix.Timespec{})
	if err != nil {
		return false, err
	}
	if n != 0 && events[0].Flags&unix.EV_ERROR != 0 {
		return false, unix.Errno(events[0].Data)
	}
	if n != 0 && events[0].Ident == uint64(pid) && events[0].Filter == unix.EVFILT_PROC && events[0].Fflags&unix.NOTE_EXIT != 0 {
		return true, nil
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
		if n == 0 {
			continue
		}
		if events[0].Flags&unix.EV_ERROR != 0 {
			return false, unix.Errno(events[0].Data)
		}
		if events[0].Ident == uint64(pid) && events[0].Filter == unix.EVFILT_PROC && events[0].Fflags&unix.NOTE_EXIT != 0 {
			return true, nil
		}
		return false, unix.EINVAL
	}
}
