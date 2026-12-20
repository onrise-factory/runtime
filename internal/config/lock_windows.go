//go:build windows

package config

import (
	"os"

	"golang.org/x/sys/windows"
)

// lockFile blocks until it holds an exclusive lock on f's full range.
// The lock is released by unlockFile or by closing f (including on
// process exit), so there is never a stale lock to detect or break.
func lockFile(f *os.File) error {
	var overlapped windows.Overlapped
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, 1, 0, &overlapped)
}

// unlockFile releases the lock lockFile acquired on f.
func unlockFile(f *os.File) error {
	var overlapped windows.Overlapped
	return windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &overlapped)
}

// hasDisallowedPermissionBits always reports false on Windows: the
// unix exact-mode permission model this check defends against does
// not exist there.
func hasDisallowedPermissionBits(_ os.FileMode) bool {
	return false
}

// tokenReadFlags is the flag readValidTokenInRoot's Root.OpenFile call
// uses to open the token file for reading its content. Windows has no
// O_NOFOLLOW; the preceding Lstat type check, plus Windows' own
// reparse-point handling, is relied on instead.
const tokenReadFlags = os.O_RDONLY
