//go:build linux

package procs

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// groupMembersAllZombieOrGone scans /proc for every process whose process
// group (proc(5) field 5, pgrp) equals pgid, and reports whether every one
// it finds is already a zombie: exited, but only waiting for whoever is
// now its parent to reap it. kill(-pgid, 0) still succeeds as long as such
// a zombie remains, which groupIsEmptyAfterKill must not mistake for a
// live group member. ok is false if /proc could not be listed at all, or
// if the listing itself cannot be trusted to be complete (see
// procListingComplete), in which case the caller should fall back to
// treating the group as not yet empty.
//
// A pid's stat read can fail for reasons other than that pid being gone:
// under hidepid=1, another user's entry is listed but unreadable
// (EACCES), and statErrMeansGone only treats a not-exist error as "this
// pid is gone" for exactly that reason -- anything else is treated as "a
// process might still be here that this scan simply could not read,"
// which must make the whole scan report not-empty rather than silently
// skip that pid as if it had exited. That alone is not enough, though:
// under hidepid=2 (or "invisible"), another user's /proc/<pid> directory
// does not merely fail to read -- it is omitted from the directory
// listing entirely, with no error to classify at all, so a live member
// owned by someone else could never be seen by this loop in the first
// place. procListingComplete guards against exactly that by refusing to
// trust the listing when that can happen.
func groupMembersAllZombieOrGone(pgid int) (allZombie, ok bool) {
	if !procListingComplete() {
		return false, false
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return false, false
	}
	for _, entry := range entries {
		pid, convErr := strconv.Atoi(entry.Name())
		if convErr != nil {
			continue
		}
		state, _, pgrp, statErr := readProcStat(pid)
		if statErr != nil {
			if statErrMeansGone(statErr) {
				continue
			}
			return false, true
		}
		if pgrp != pgid {
			continue
		}
		if state != "Z" && state != "X" {
			return false, true
		}
	}
	return true, true
}

// statErrMeansGone reports whether err, from reading a process's /proc
// stat entry, means that process no longer exists at all (ENOENT: its
// /proc/<pid> directory is simply gone), as opposed to existing but being
// unreadable for some other reason -- a hidepid policy, a permission
// error, a malformed read. Only a definite not-exist result may be
// treated as "gone"; anything else must be treated conservatively, as a
// process that might still be alive and simply could not be read.
func statErrMeansGone(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}

// procListingComplete reports whether listing /proc can be trusted to
// include every process this caller is permitted to act on. It is false
// if /proc is mounted with a hidepid value other than 0/off, or with
// subset=pid, and this process is not euid 0: either option can make
// another user's still-live process not show up in /proc at all (not
// merely unreadable, which statErrMeansGone already handles), which
// groupMembersAllZombieOrGone has no way to detect once it has happened
// -- there is no error to classify for an entry that was never listed.
// Root is exempt because hidepid does not restrict it. If
// /proc/self/mountinfo cannot be read or parsed, or it has no entry for
// /proc at all, this also reports false, conservatively. The mount
// option cannot change for the life of this process, so the result is
// computed once.
var procListingComplete = sync.OnceValue(computeProcListingComplete)

func computeProcListingComplete() bool {
	if os.Geteuid() == 0 {
		return true
	}
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(data), "\n") {
		mountPoint, superOpts, ok := parseMountinfoLine(line)
		if !ok || mountPoint != "/proc" {
			continue
		}
		return !procSuperOptsRestrictVisibility(superOpts)
	}
	return false
}

// parseMountinfoLine parses one line of /proc/self/mountinfo (format
// documented in proc(5)) into its mount point (field 5) and its
// filesystem-specific super options (the field after the "-" separator
// that ends the optional-fields list, third from there: filesystem
// type, mount source, super options).
func parseMountinfoLine(line string) (mountPoint, superOpts string, ok bool) {
	fields := strings.Fields(line)
	sep := -1
	for i, f := range fields {
		if f == "-" {
			sep = i
			break
		}
	}
	if sep < 0 || len(fields) < 5 || sep+3 >= len(fields) {
		return "", "", false
	}
	return fields[4], fields[sep+3], true
}

// procSuperOptsRestrictVisibility reports whether superOpts (a procfs
// mount's comma-separated super options) sets hidepid to anything other
// than 0/off, or sets subset=pid: either makes another user's process
// entries disappear from /proc for a non-root caller.
func procSuperOptsRestrictVisibility(superOpts string) bool {
	for _, opt := range strings.Split(superOpts, ",") {
		key, val, hasVal := strings.Cut(opt, "=")
		if !hasVal {
			continue
		}
		switch key {
		case "hidepid":
			if val != "0" && val != "off" {
				return true
			}
		case "subset":
			if val == "pid" {
				return true
			}
		}
	}
	return false
}
