package file

import (
	"fmt"
	"path/filepath"
	"strings"
)

// ForbiddenPathError reports that a key path resolves inside a worktree
// or scenarios directory, where the signing key must never be reachable.
type ForbiddenPathError struct {
	Path string
}

// Error returns "signer: key path <path> resolves inside a worktree or
// scenarios directory, refusing to use it".
func (e *ForbiddenPathError) Error() string {
	return fmt.Sprintf("signer: key path %s resolves inside a worktree or scenarios directory, refusing to use it", e.Path)
}

// forbiddenSubdirs are the ONRISE_HOME subdirectories (see docs/MVP
// "Shared definitions", D4 and D6) a key path must never resolve into.
var forbiddenSubdirs = []string{"worktrees", "holdout-worktrees", "scenarios"}

// checkNotForbidden canonicalizes keyPath and refuses it if it resolves
// inside any of home's forbidden subdirectories. It performs no
// filesystem write, only the stats canonicalize needs to resolve
// existing-ancestor symlinks, so it is safe to call before keyDir is
// created. It returns keyPath's canonical form on success, for use as
// the display path by every later check and error.
func checkNotForbidden(home, keyPath string) (string, error) {
	canonKeyPath, err := canonicalize(keyPath)
	if err != nil {
		return "", fmt.Errorf("signer: resolve key path %s: %w", keyPath, err)
	}

	for _, subdir := range forbiddenSubdirs {
		root := filepath.Join(home, subdir)
		canonRoot, err := canonicalize(root)
		if err != nil {
			return "", fmt.Errorf("signer: resolve %s: %w", root, err)
		}
		if isInside(canonKeyPath, canonRoot) {
			return "", &ForbiddenPathError{Path: canonKeyPath}
		}
	}

	return canonKeyPath, nil
}

// isInside reports whether path is root itself or lies under it,
// compared component-wise with filepath.Rel rather than by string
// prefix, so a sibling such as "worktrees-other" is not mistaken for
// being inside "worktrees".
func isInside(path, root string) bool {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
