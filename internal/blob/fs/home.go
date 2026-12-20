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

// ensureBlobsDir is ensureDir for blobsDirName ("blobs") specifically,
// but resolved through homeRoot — an *os.Root opened on ONRISE_HOME —
// rather than by path. New then opens blobsDirName itself through
// homeRoot too (homeRoot.OpenRoot), so the two operations share one
// confined resolution with no window between them for blobsDirName to
// be swapped for a symlink pointing outside ONRISE_HOME: that OpenRoot
// call is what actually refuses such a symlink (the same way it refuses
// one inside an ordinary key), not this function. The Lstat here exists
// only to give a clearer error than OpenRoot's own ("path escapes from
// parent") when it sees the symlink first.
func ensureBlobsDir(homeRoot *os.Root, logger *slog.Logger) error {
	info, err := homeRoot.Lstat(blobsDirName)
	switch {
	case err == nil:
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("fs: %s is a symlink under %s, refusing to use it as the blob root", blobsDirName, homeRoot.Name())
		}
		if perm := info.Mode().Perm(); perm&^0o700 != 0 {
			logger.Warn("tightening ONRISE_HOME directory permissions", "path", filepath.Join(homeRoot.Name(), blobsDirName), "found_mode", perm.String())
			if err := homeRoot.Chmod(blobsDirName, 0o700); err != nil { //nolint:gosec // 0700 is the directory's own target mode (owner-only), not world-writable
				return fmt.Errorf("fs: chmod %s under %s: %w", blobsDirName, homeRoot.Name(), err)
			}
		}
		return nil
	case os.IsNotExist(err):
		if err := homeRoot.Mkdir(blobsDirName, 0o700); err != nil {
			return fmt.Errorf("fs: create %s under %s: %w", blobsDirName, homeRoot.Name(), err)
		}
		return nil
	default:
		return fmt.Errorf("fs: lstat %s under %s: %w", blobsDirName, homeRoot.Name(), err)
	}
}
