package worktree

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
)

// resolveRoot returns the directory New should use: dir if non-empty
// (WithRoot), else $ONRISE_HOME if set and non-empty, else
// "<os.UserHomeDir()>/.onrise". Own copy of internal/blob/fs's
// resolveRoot, following the same precedence (no shared helper exists
// across packages; see research.md).
func resolveRoot(dir string) (string, error) {
	if dir != "" {
		return dir, nil
	}
	if env := os.Getenv("ONRISE_HOME"); env != "" {
		return env, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("worktree: resolve home directory: %w", err)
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
				return fmt.Errorf("worktree: create %s: %w", path, err)
			}
			return nil
		}
		return fmt.Errorf("worktree: stat %s: %w", path, err)
	}

	perm := info.Mode().Perm()
	if perm&^0o700 != 0 {
		logger.Warn("tightening worktrees directory permissions", "path", path, "found_mode", perm.String())
		if err := os.Chmod(path, 0o700); err != nil { //nolint:gosec // 0700 is the directory's own target mode (owner-only), not world-writable
			return fmt.Errorf("worktree: chmod %s: %w", path, err)
		}
	}
	return nil
}
