//go:build unix

package config

import (
	"os"

	"golang.org/x/sys/unix"
)

// lockFile blocks until it holds an exclusive kernel advisory lock on
// f's open file description. The lock belongs to the open file
// description, so separate goroutines that each open the file contend
// exactly like separate processes. The kernel releases the lock when
// the holder closes f or its process dies, so there is never a stale
// lock to detect or break.
func lockFile(f *os.File) error {
	return unix.Flock(int(f.Fd()), unix.LOCK_EX)
}

// unlockFile releases the lock lockFile acquired on f.
func unlockFile(f *os.File) error {
	return unix.Flock(int(f.Fd()), unix.LOCK_UN)
}

// tokenFileExactMode is the only permission-bit pattern ever accepted
// for an existing token file. AC6 requires mode 0600 exactly, not
// merely "no wider than 0600": a file at 0400, 0200 or 0000 is just
// as wrong as one at 0644, since writeAndPublishToken always creates
// the file at exactly 0600 — anything else means some other process
// touched it, and the token must be treated as invalid and recreated
// the same way a wide-open or corrupt one would be.
const tokenFileExactMode = os.FileMode(0o600)

// hasDisallowedPermissionBits reports whether mode's permission bits
// differ from tokenFileExactMode at all, in either direction (wider
// or narrower).
func hasDisallowedPermissionBits(mode os.FileMode) bool {
	return mode.Perm() != tokenFileExactMode
}
