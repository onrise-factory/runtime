//go:build linux

package procs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// errUntrustworthyProcListing is childrenOf's error when /proc cannot be
// trusted to list every adopted descendant -- see procListingIsComplete.
// An empty result is never treated as "no children" when this is the
// cause: reapAdoptedDescendants must report the outcome as unresolved.
var errUntrustworthyProcListing = errors.New("procs: /proc listing cannot be trusted to include every adopted descendant")

// reapAdoptedDescendants repeatedly discovers, kills and reaps every
// descendant the Linux kernel has reparented to self (this process, the
// dedicated launch parent) because becomeChildSubreaper made it the
// nearest subreaper ancestor: specifically, a descendant that called
// setsid(2), leaving the process group killAndConfirmAgent signals,
// whose own immediate parent has since died. It loops because killing
// one adopted descendant can itself orphan further descendants beneath
// it -- a chain of setsid'd processes -- which only then reparent here
// in turn; it ends only once a full scan finds none left, or ctx is
// done, in which case the caller must treat the outcome as unresolved,
// never as success, exactly like ErrCleanupUncertain elsewhere in this
// package.
func reapAdoptedDescendants(ctx context.Context) error {
	self := os.Getpid()
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%w: %v", ErrCleanupUncertain, err)
		}
		children, err := childrenOf(self)
		if err != nil {
			return fmt.Errorf("%w: listing adopted descendants: %v", ErrCleanupUncertain, err)
		}
		if len(children) == 0 {
			return nil
		}
		for _, pid := range children {
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("%w: %v", ErrCleanupUncertain, err)
			}
			if err := killAndReapOwnedChild(ctx, pid); err != nil {
				return fmt.Errorf("%w: adopted descendant pid %d: %v", ErrCleanupUncertain, pid, err)
			}
		}
	}
}

// childrenOf lists the pids of every process /proc currently reports as
// a direct child of parent (its /proc/<pid>/stat ppid, field 4). This is
// only the cheap first filter reapAdoptedDescendants uses to find
// candidates: it is never itself trusted as proof of custody, since the
// listing can race a pid's own exit or reuse -- killAndReapOwnedChild
// re-proves ownership through the kernel before signalling anything.
//
// Mirrors groupMembersAllZombieOrGone's own /proc scan: procListingIsComplete
// is checked both before and after os.ReadDir for the same reason given
// there (a hidepid/subset remount can land mid-scan), and a pid that
// disappears between listing and reading its stat is skipped, not
// treated as an error, via the same statErrMeansGone rule.
func childrenOf(parent int) ([]int, error) {
	if !procListingIsComplete() {
		return nil, errUntrustworthyProcListing
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var children []int
	for _, entry := range entries {
		pid, convErr := strconv.Atoi(entry.Name())
		if convErr != nil {
			continue
		}
		_, _, _, ppid, statErr := readProcStat(pid)
		if statErr != nil {
			if statErrMeansGone(statErr) {
				continue
			}
			return nil, statErr
		}
		if ppid == parent {
			children = append(children, pid)
		}
	}
	if !procListingIsComplete() {
		return nil, errUntrustworthyProcListing
	}
	return children, nil
}

// killAndReapOwnedChild kills and reaps pid, a candidate childrenOf's
// /proc listing reported as a direct child of self, but only once a
// pidfd and a P_PIDFD waitid have proven the kernel itself still
// considers it this process's child: a pidfd pins the exact process
// instance that pid number denoted at open time, immune to the pid
// later being reused by an unrelated process, and waitid's
// WNOHANG|WEXITED probe fails with ECHILD for any pidfd that is not, or
// is no longer, this process's own child -- live or already exited --
// which must then never be signalled, whatever the /proc listing said.
//
// Reaping is bounded by ctx, mirroring boundedCmdWait: a descendant
// stuck in an uninterruptible sleep after SIGKILL leaves the reap
// goroutine running past this call's own return; it alone closes pidfd,
// once it completes, so a timing out caller never races that close
// against the still-pending waitid.
func killAndReapOwnedChild(ctx context.Context, pid int) error {
	pidfd, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		if errors.Is(err, unix.ESRCH) {
			return nil
		}
		return err
	}

	if err := unix.Waitid(unix.P_PIDFD, pidfd, nil, unix.WEXITED|unix.WNOHANG, nil); err != nil {
		_ = unix.Close(pidfd)
		if errors.Is(err, unix.ECHILD) || errors.Is(err, unix.ESRCH) {
			return nil
		}
		return err
	}

	if err := unix.PidfdSendSignal(pidfd, unix.SIGKILL, nil, 0); err != nil && !errors.Is(err, unix.ESRCH) {
		_ = unix.Close(pidfd)
		return err
	}

	done := make(chan error, 1)
	go func() {
		done <- unix.Waitid(unix.P_PIDFD, pidfd, nil, unix.WEXITED, nil)
		_ = unix.Close(pidfd)
	}()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, unix.ECHILD) {
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
