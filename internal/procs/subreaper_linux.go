//go:build linux

package procs

import "golang.org/x/sys/unix"

// becomeChildSubreaper marks this process as a Linux child subreaper
// (PR_SET_CHILD_SUBREAPER): once a descendant calls setsid(2) -- leaving
// the process group killAndConfirmAgent signals -- and its own immediate
// parent later dies, the kernel reparents it here, the nearest subreaper
// ancestor, instead of walking all the way up to PID 1, where
// reapAdoptedDescendants could never find or clean it up.
//
// This must run before the probe or agent that might ever need adopting
// from is started: subreaper status only governs where a future
// reparenting event lands, not which descendants already exist, so
// calling it late would race the very first child this helper starts.
func becomeChildSubreaper() error {
	return unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0)
}
