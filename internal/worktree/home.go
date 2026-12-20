package worktree

import (
	"fmt"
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
