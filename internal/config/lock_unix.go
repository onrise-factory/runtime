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
// does not, by itself, reject a same-directory symlink here: *os.Root
// plainly does follow a symlink that resolves inside the root (it
// refuses only one that is absolute, or that escapes the root), no
// matter what flags the caller passes — Root's own no-follow syscall
// fires regardless, and Root resolves the link itself whenever it
// finds one, rather than failing the open. Rejecting a same-directory
// symlink named "token" is therefore the preceding Lstat's job (Lstat
// never follows, so it sees the symlink itself), not this open call's.
// What this flag, and opening-then-stat-then-reading from the one
// resulting handle, actually buys is TOCTOU safety: the entry Lstat
// approved can still be swapped out for something else (including a
// symlink Root is willing to follow) between the Lstat and this open,
// so readValidTokenInRoot also calls os.SameFile on the Lstat result
// and this handle's Stat — that comparison, not this flag, is what
// rejects a swapped-in entry; once it holds, the handle's Stat() and
// the bytes subsequently read from it both describe the exact same
// inode no matter what happens to the directory entry afterward.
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
