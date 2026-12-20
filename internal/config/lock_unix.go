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

// hasDisallowedPermissionBits reports whether mode's permission bits
// include any group or other bits (any of rwx for group or other), a
// token file must never have regardless of the owner bits it was
// created with.
func hasDisallowedPermissionBits(mode os.FileMode) bool {
	return mode.Perm()&0o077 != 0
}
