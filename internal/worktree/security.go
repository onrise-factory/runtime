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

// maxRunIDLength bounds runID so it cannot be used to build an
// unreasonably long path component or ref name.
const maxRunIDLength = 100

// validateRunID rejects runID unless it matches runIDPattern, contains
// no ".." segment, does not end in "." or ".lock", and is at most
// maxRunIDLength characters. This doubles as git branch-name safety:
// runID becomes the suffix of "onrise/<runID>", and git's own
// `check-ref-format` rejects a ref component that is empty, contains
// "..", "@{", "~", "^", ":", "?", "*", "[", a space or a control
// character, or ends in "." or ".lock" — runIDPattern's charset already
// excludes everything but the last two, which are checked explicitly
// below.
func validateRunID(runID string) error {
	if len(runID) > maxRunIDLength {
		return fmt.Errorf("worktree: run ID %q is longer than %d characters: %w", runID, maxRunIDLength, ErrInvalidRunID)
	}
	if !runIDPattern.MatchString(runID) {
		return fmt.Errorf("worktree: run ID %q does not match %s: %w", runID, runIDPattern.String(), ErrInvalidRunID)
	}
	if strings.Contains(runID, "..") {
		return fmt.Errorf("worktree: run ID %q contains \"..\": %w", runID, ErrInvalidRunID)
	}
	if strings.HasSuffix(runID, ".") {
		return fmt.Errorf("worktree: run ID %q ends with \".\": %w", runID, ErrInvalidRunID)
	}
	if strings.HasSuffix(runID, ".lock") {
		return fmt.Errorf("worktree: run ID %q ends with \".lock\": %w", runID, ErrInvalidRunID)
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

// containsControlChar reports whether s contains a newline or any
// other ASCII control character (0x00-0x1F or 0x7F). addWorktree
// parses `git worktree list --porcelain` line by line rather than with
// its NUL-terminated -z form, which needs git >= 2.36 — above this
// package's MinGitVersion floor, chosen to match Ubuntu 22.04's git
// 2.34 (see the package doc comment's threat-model note). A path
// containing a newline would appear as more than one line in that
// output, so validateRoot refuses to let this run's own path ever
// become one.
func containsControlChar(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// validateRoot rejects root if, after resolving symlinks, it is inside
// or contains any of the given protected directories, or either its
// unresolved or resolved path contains a newline or other control
// character. The unresolved check matters on its own: root (or one of
// its ancestors) can be a symlink whose own name contains a newline
// but whose target does not, in which case resolving symlinks first —
// as Create itself must, to compare against protected directories —
// would clean the newline away before it could be caught, while the
// unresolved string is exactly what Create still passes to `git
// worktree add` as an argument. Each protected directory is resolved
// the same deepest-existing-ancestor way as root, so a protected
// directory that does not exist yet cannot be raced past validation
// performed before it was created.
func validateRoot(root string, protected ...string) error {
	if containsControlChar(root) {
		return fmt.Errorf("worktree: root %q contains a newline or other control character: %w", root, ErrUnsafeRoot)
	}

	resolvedRoot, err := resolveDeepExisting(root)
	if err != nil {
		return err
	}
	if containsControlChar(resolvedRoot) {
		return fmt.Errorf("worktree: resolved root %q contains a newline or other control character: %w", resolvedRoot, ErrUnsafeRoot)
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
