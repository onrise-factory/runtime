//go:build unix

package config

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// tokenReadFlags is the flag readValidTokenInRoot's Root.OpenFile call
// uses to open the token file for reading its content, after Lstat
// has already confirmed the entry is a regular file. syscall.O_NOFOLLOW
// documents that intent, but it is not, by itself, what rejects a
// same-directory symlink: *os.Root's own OpenFile implementation
// already forces O_NOFOLLOW onto the underlying openat(2) call for
// every open that is not O_CREATE|O_EXCL, and when that no-follow
// check fires, Root resolves (follows) the link itself whenever it
// points to a location inside the root — because Root treats an
// in-root symlink as ordinary path traversal, only a symlink that
// escapes the root is refused. Rejecting a same-directory symlink
// named "token" is therefore the preceding Lstat's job (Lstat never
// follows, so it sees the symlink itself), not this open call's. What
// this flag, and opening-then-stat-then-reading from the one
// resulting handle, actually buys is TOCTOU safety for the content
// check: the handle's Stat() and the bytes subsequently read from it
// both describe the exact same inode no matter what happens to the
// directory entry afterward, so a concurrent replacement of "token"
// (by this package's own recreateToken, or by anything else) cannot
// make the permission/type check describe different bytes than the
// ones actually returned.
const tokenReadFlags = os.O_RDONLY | syscall.O_NOFOLLOW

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
