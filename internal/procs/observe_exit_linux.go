package procs

import (
	"context"
	"errors"
	"time"

	"golang.org/x/sys/unix"
)

// ObserveChildExit observes a child with the start token captured at launch
// without reaping it. The caller must keep the child waitable.
func ObserveChildExit(ctx context.Context, pid int, startTime int64) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if pid <= 0 || startTime == 0 {
		return false, unix.EINVAL
	}
	for {
		actual, err := readStartTime(pid)
		if err != nil {
			return false, err
		}
		if actual != startTime {
			return false, unix.ESTALE
		}
		var info unix.Siginfo
		err = unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOHANG|unix.WNOWAIT, nil)
		if err == nil && info.Signo != 0 {
			actual, err = readStartTime(pid)
			if err != nil {
				return false, err
			}
			if actual != startTime {
				return false, unix.ESTALE
			}
			return true, nil
		}
		if err != nil && !errors.Is(err, unix.EINTR) {
			return false, err
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}
