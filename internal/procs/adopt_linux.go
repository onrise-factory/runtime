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
// in turn; it ends only once a full scan finds none left AND an
// independent kernel check agrees (see verifyNoChildrenRemainKernel), or
// ctx is done, in which case the caller must treat the outcome as
// unresolved, never as success, exactly like ErrCleanupUncertain
// elsewhere in this package.
//
// ctx is rechecked after every childrenOf call, not only before it:
// childrenOf's own /proc scan can take real time (an adversarially large
// /proc, or just host contention), and a deadline that expired during
// that scan must never be treated as though the result it returned --
// clean or not -- was still gathered within bounds.
func reapAdoptedDescendants(ctx context.Context) error {
	self := os.Getpid()
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%w: %v", ErrCleanupUncertain, err)
		}
		children, err := childrenOfFn(ctx, self)
		if err != nil {
			return fmt.Errorf("%w: listing adopted descendants: %v", ErrCleanupUncertain, err)
		}
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("%w: %v", ErrCleanupUncertain, err)
		}
		if len(children) == 0 {
			return verifyNoChildrenRemainKernel(ctx)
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

// childrenOfFn is childrenOf, called through a var so tests can simulate
// a /proc view that misses a real child (standing in for a remount or
// pid-namespace mismatch, with no actual mount ever touched) and prove
// verifyNoChildrenRemainKernel's independent check catches it.
var childrenOfFn = childrenOf

// childrenOf lists the pids of every process /proc currently reports as
// a direct child of parent (its /proc/<pid>/stat ppid, field 4). This is
// only the cheap first filter reapAdoptedDescendants uses to find
// candidates: it is never itself trusted as proof of custody, since the
// listing can race a pid's own exit or reuse -- killAndReapOwnedChild
// re-proves ownership through the kernel before signalling anything --
// nor, on an empty result, as proof of absence: procListingIsComplete
// only catches a hidepid/subset remount, not every way /proc can fail to
// describe this process's own pid namespace (a /proc bind-mounted from
// elsewhere, or remounted again after this check, for instance), so
// reapAdoptedDescendants always cross-checks an empty result against the
// kernel's own child bookkeeping before ever accepting it as final.
//
// Mirrors groupMembersAllZombieOrGone's own /proc scan: procListingIsComplete
// is checked both before and after os.ReadDir for the same reason given
// there (a hidepid/subset remount can land mid-scan), and a pid that
// disappears between listing and reading its stat is skipped, not
// treated as an error, via the same statErrMeansGone rule. ctx bounds the
// scan itself, checked on every entry, not only before or after it.
func childrenOf(ctx context.Context, parent int) ([]int, error) {
	if !procListingIsComplete() {
		return nil, errUntrustworthyProcListing
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var children []int
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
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

// waitidNoChildrenFn is the raw waitid(P_ALL, ...) call
// verifyNoChildrenRemainKernel uses, indirected so a test can
// deterministically simulate ctx expiring during this exact kernel
// check -- the very race the ctx recheck right below guards -- instead
// of relying on real scheduling timing to land in that window.
var waitidNoChildrenFn = func() error {
	return unix.Waitid(unix.P_ALL, 0, nil, unix.WEXITED|unix.WNOHANG|unix.WNOWAIT|unix.WALL, nil)
}

// verifyNoChildrenRemainKernel cross-checks a childrenOf scan that
// reported zero candidates against the kernel's own child-reaper
// bookkeeping, entirely independent of /proc: waitid(P_ALL, ...) with
// WNOHANG|WNOWAIT|WALL returns ECHILD only when this process genuinely
// has no children left at all -- live or already exited but unreaped,
// ordinary children or clone-style thread children alike -- no matter
// whether /proc is mounted at all, mounted with permissive options, for
// this process's own pid namespace, or unchanged since startup. An empty
// /proc scan is never, by itself, accepted as the final word that
// cleanup is done: this is that required second, independent proof.
// Anything else -- a real child the kernel still has that the scan
// missed, or any error from the check itself -- fails closed as
// ErrCleanupUncertain, never as a silently accepted "clean".
//
// ECHILD alone is still not enough: it only proves the kernel had no
// children at the instant waitidNoChildrenFn ran, not that this
// happened within ctx's own bound. The non-blocking syscall itself is
// normally near-instant, but scheduling delay on a loaded host can let
// ctx's deadline pass between the last check in the caller's loop and
// this one returning, so ctx is rechecked once more right here, after
// a genuine ECHILD, before it is ever accepted as success.
func verifyNoChildrenRemainKernel(ctx context.Context) error {
	err := waitidNoChildrenFn()
	if errors.Is(err, unix.ECHILD) {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("%w: %v (kernel reported no children, but not within ctx's deadline)", ErrCleanupUncertain, ctxErr)
		}
		return nil
	}
	if err == nil {
		return fmt.Errorf("%w: the kernel reports a child this process still owns that the /proc scan did not account for", ErrCleanupUncertain)
	}
	return fmt.Errorf("%w: independent kernel child-check failed: %v", ErrCleanupUncertain, err)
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
