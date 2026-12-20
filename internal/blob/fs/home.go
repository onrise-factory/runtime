package fs

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
)

// resolveRoot returns the directory New should use: dir if non-empty
// (WithRoot), else $ONRISE_HOME if set and non-empty, else
// "<os.UserHomeDir()>/.onrise".
func resolveRoot(dir string) (string, error) {
	if dir != "" {
		return dir, nil
	}
	if env := os.Getenv("ONRISE_HOME"); env != "" {
		return env, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("fs: resolve home directory: %w", err)
	}
	return filepath.Join(home, ".onrise"), nil
}

// ensureDir makes sure path exists at mode 0700: if missing, it is
// created; if it exists with a mode wider than 0700, it is chmod'd to
// 0700 and logger logs exactly one warning naming path and the mode
// found. A path already at exactly 0700, or narrower, produces no
// warning and no chmod.
func ensureDir(path string, logger *slog.Logger) error {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			if err := os.MkdirAll(path, 0o700); err != nil {
				return fmt.Errorf("fs: create %s: %w", path, err)
			}
			return nil
		}
		return fmt.Errorf("fs: stat %s: %w", path, err)
	}

	perm := info.Mode().Perm()
	if perm&^0o700 != 0 {
		logger.Warn("tightening ONRISE_HOME directory permissions", "path", path, "found_mode", perm.String())
		if err := os.Chmod(path, 0o700); err != nil { //nolint:gosec // 0700 is the directory's own target mode (owner-only), not world-writable
			return fmt.Errorf("fs: chmod %s: %w", path, err)
		}
	}
	return nil
}

// ensureBlobsDir is ensureDir for "<root>/blobs" specifically: before
// doing anything else, it rejects path if it already exists as a
// symlink (checked with os.Lstat, never os.Stat, which would follow
// it). New's os.OpenRoot call that follows cannot itself reject this: it
// resolves its own argument with an ordinary path lookup, and the
// confinement os.Root provides only applies to names looked up through
// it afterward.
func ensureBlobsDir(path string, logger *slog.Logger) error {
	info, err := os.Lstat(path)
	switch {
	case err == nil:
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("fs: blobs directory %s is a symlink, refusing to use it as the blob root", path)
		}
	case !os.IsNotExist(err):
		return fmt.Errorf("fs: lstat %s: %w", path, err)
	}
	return ensureDir(path, logger)
}
