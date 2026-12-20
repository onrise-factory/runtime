package file

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// canonicalize returns the absolute path with every existing-ancestor
// symlink resolved, even when path itself does not yet exist: it
// resolves the deepest existing ancestor with filepath.EvalSymlinks and
// rejoins the not-yet-existing suffix. Error messages use this form so
// a path reached through a symlink is reported, and compared against
// forbidden locations, by where it actually resolves.
func canonicalize(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}

	existing := abs
	var suffix []string
	for {
		if _, err := os.Lstat(existing); err == nil {
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(existing)
		if parent == existing {
			break
		}
		suffix = append([]string{filepath.Base(existing)}, suffix...)
		existing = parent
	}

	resolved, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return "", err
	}
	return filepath.Join(append([]string{resolved}, suffix...)...), nil
}
