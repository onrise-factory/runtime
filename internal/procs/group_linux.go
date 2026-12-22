//go:build linux

package procs

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// groupMembersAllZombieOrGone scans /proc for every process whose process
// group (proc(5) field 5, pgrp) equals pgid, and reports whether every one
// it finds is already a zombie: exited, but only waiting for whoever is
// now its parent to reap it. kill(-pgid, 0) still succeeds as long as such
// a zombie remains, which groupIsEmptyAfterKill must not mistake for a
// live group member. ok is false if /proc could not be listed at all, or
// if the listing itself cannot be trusted to be complete (see
// procListingIsComplete), in which case the caller should fall back to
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
// place. procListingIsComplete guards against exactly that by refusing
// to trust the listing when that can happen.
//
// procListingIsComplete is checked both before and after the os.ReadDir
// call, and the scan is trusted only if both say the listing is
// complete: /proc can be remounted with a restrictive hidepid or
// subset=pid option at any time, including in the narrow window the
// scan itself takes to run, and checking only once could miss that.
func groupMembersAllZombieOrGone(pgid int) (allZombie, ok bool) {
	if !procListingIsComplete() {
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
		state, _, pgrp, _, statErr := readProcStat(pid)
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
	if !procListingIsComplete() {
		return false, false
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

// procListingIsComplete reports whether listing /proc right now can be
// trusted to include every process this caller is permitted to act on.
// It is false if ANY mountinfo record whose mount point is /proc carries
// a hidepid value other than 0/off, or subset=pid, in its super options:
// either can make another user's still-live process not show up in
// /proc at all (not merely unreadable, which statErrMeansGone already
// handles), which groupMembersAllZombieOrGone has no way to detect once
// it has happened -- there is no error to classify for an entry that was
// never listed. Every record is checked, not just the first: mounts can
// be stacked at /proc, so an earlier, unrestricted record could
// otherwise be shadowed by a later, restrictive one, or vice versa.
//
// There is deliberately no euid==0 shortcut: the kernel's hidepid
// exemptions are the gid= mount option and ptrace permission, neither
// of which is the caller's uid, so a root process can still have
// another user's group member hidden from it.
//
// If /proc/self/mountinfo cannot be read or parsed, or it has no record
// for /proc at all, this reports false, conservatively. Nothing here is
// cached: /proc can be remounted with new options at any time, so each
// call re-reads mountinfo fresh. This only runs from the post-SIGKILL
// poll, which is not a hot path, so the cost is acceptable.
func procListingIsComplete() bool {
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return false
	}
	return mountinfoProcListingComplete(string(data))
}

// mountinfoProcListingComplete is procListingIsComplete's decision,
// applied to already-read /proc/self/mountinfo content: false unless at
// least one record's mount point is /proc, and no record whose mount
// point is /proc is restrictive. Checking every record, not just the
// first, matters because mounts can be stacked at /proc: mountinfo does
// not say here which stacked record is the one actually in effect, so
// treating only the first match as authoritative could miss a
// restrictive record stacked either above or below an unrestricted one.
func mountinfoProcListingComplete(mountinfo string) bool {
	foundProcMount := false
	for _, line := range strings.Split(mountinfo, "\n") {
		mountPoint, superOpts, ok := parseMountinfoLine(line)
		if !ok || mountPoint != "/proc" {
			continue
		}
		foundProcMount = true
		if procSuperOptsRestrictVisibility(superOpts) {
			return false
		}
	}
	return foundProcMount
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
