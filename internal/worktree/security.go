package worktree

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// ErrInvalidRunID is wrapped into the error every exported method
// returns when runID is empty, contains a path separator or "..", or is
// not a valid single git branch-name component.
var ErrInvalidRunID = errors.New("worktree: invalid run ID")

// ErrUnsafeRoot is wrapped into Create's error when the computed
// worktree root is, after resolving symlinks, inside or containing
// ONRISE_HOME/scenarios or ONRISE_HOME/keys.
var ErrUnsafeRoot = errors.New("worktree: root is inside or contains a protected directory")

var runIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// validateRunID rejects runID unless it matches runIDPattern and
// contains no ".." segment. This doubles as git branch-name safety:
// runID becomes the suffix of "onrise/<runID>", and the charset here is
// strictly narrower than git's own ref-name rules.
func validateRunID(runID string) error {
	if !runIDPattern.MatchString(runID) {
		return fmt.Errorf("worktree: run ID %q does not match %s: %w", runID, runIDPattern.String(), ErrInvalidRunID)
	}
	if strings.Contains(runID, "..") {
		return fmt.Errorf("worktree: run ID %q contains \"..\": %w", runID, ErrInvalidRunID)
	}
	return nil
}

// resolveDeepExisting resolves symlinks on path's deepest existing
// ancestor, then rejoins path's remaining, not-yet-created suffix onto
// that resolved ancestor. This lets validateRoot reason about a path
// that does not exist yet (the worktree root, before Create's first
// run) the same way it reasons about one that already does.
func resolveDeepExisting(path string) (string, error) {
	path = filepath.Clean(path)

	cur := path
	var suffix []string
	for {
		if _, err := os.Lstat(cur); err == nil {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		suffix = append([]string{filepath.Base(cur)}, suffix...)
		cur = parent
	}

	resolved, err := filepath.EvalSymlinks(cur)
	if err != nil {
		return "", fmt.Errorf("worktree: resolve symlinks on %s: %w", cur, err)
	}
	return filepath.Join(append([]string{resolved}, suffix...)...), nil
}

// contains reports whether resolved path a is at or under resolved path
// b (b == a, or b is an ancestor of a).
func contains(b, a string) bool {
	rel, err := filepath.Rel(b, a)
	if err != nil {
		return false
	}
	return rel == "." || !strings.HasPrefix(rel, "..")
}

// validateRoot rejects root if, after resolving symlinks, it is inside
// or contains any of the given protected directories. Each protected
// directory is resolved the same deepest-existing-ancestor way as root,
// so a protected directory that does not exist yet cannot be raced past
// validation performed before it was created.
func validateRoot(root string, protected ...string) error {
	resolvedRoot, err := resolveDeepExisting(root)
	if err != nil {
		return err
	}

	for _, p := range protected {
		resolvedP, err := resolveDeepExisting(p)
		if err != nil {
			return err
		}
		if contains(resolvedRoot, resolvedP) {
			return fmt.Errorf("worktree: root %s contains protected directory %s: %w", root, p, ErrUnsafeRoot)
		}
		if contains(resolvedP, resolvedRoot) {
			return fmt.Errorf("worktree: root %s is inside protected directory %s: %w", root, p, ErrUnsafeRoot)
		}
	}
	return nil
}
