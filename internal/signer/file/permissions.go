package file

import (
	"fmt"
	"io/fs"
)

// WideModeError reports that a key file or its containing directory has
// a permission bit set beyond what it should: a group or other bit on
// the file (want 0600 or narrower) or on the directory (want 0700 or
// narrower).
type WideModeError struct {
	Path string
	Mode fs.FileMode
	Kind string // "file" or "directory"
	Want fs.FileMode
}

// Error returns, for example, "signer: key file <path> has mode 0644,
// want 0600 or narrower; fix it with: chmod 0600 <path>".
func (e *WideModeError) Error() string {
	return fmt.Sprintf(
		"signer: key %s %s has mode %04o, want %04o or narrower; fix it with: chmod %04o %s",
		e.Kind, e.Path, e.Mode, e.Want, e.Want, e.Path,
	)
}

// checkMode returns a *WideModeError if mode has any permission bit set
// beyond want.
func checkMode(mode fs.FileMode, path, kind string, want fs.FileMode) error {
	perm := mode.Perm()
	if perm&^want != 0 {
		return &WideModeError{Path: path, Mode: perm, Kind: kind, Want: want}
	}
	return nil
}
