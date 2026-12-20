package worktree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrWorktreeReplaced is wrapped into the error Reset, Remove and
// Create's idempotent/repair paths return when a run's directory is a
// symlink, or is no longer genuinely a git worktree of this Manager's
// source repository — for example because it was deleted and replaced
// by a symlink to an unrelated checkout between when this package last
// trusted it and when a destructive git command was about to run
// against it.
var ErrWorktreeReplaced = errors.New("worktree: run directory is not this run's own worktree of the source repository")

// verifyWorktreeIdentity confirms runRoot exists, is not a symlink, and
// is still a git worktree of m.sourceRepo: its own `rev-parse
// --show-toplevel` resolves back to itself, and its `--git-common-dir`
// resolves to the same place as m.sourceRepo's own. It returns the
// symlink-resolved real path of runRoot, which callers use for any
// destructive command that follows — rather than re-resolving runRoot
// a second time — to narrow (though, per the package doc comment, not
// fully close) the window between this check and that command.
func (m *Manager) verifyWorktreeIdentity(ctx context.Context, runRoot string) (string, error) {
	info, err := os.Lstat(runRoot)
	if err != nil {
		return "", fmt.Errorf("worktree: lstat %s: %w", runRoot, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("worktree: %s is a symlink: %w", runRoot, ErrWorktreeReplaced)
	}

	resolvedRunRoot, err := filepath.EvalSymlinks(runRoot)
	if err != nil {
		return "", fmt.Errorf("worktree: resolve %s: %w", runRoot, err)
	}

	topLevel, err := runGit(ctx, runRoot, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	resolvedTopLevel, err := filepath.EvalSymlinks(strings.TrimSpace(topLevel))
	if err != nil {
		return "", fmt.Errorf("worktree: resolve reported toplevel %s: %w", strings.TrimSpace(topLevel), err)
	}
	if resolvedTopLevel != resolvedRunRoot {
		return "", fmt.Errorf("worktree: %s's own toplevel resolves to %s, not itself: %w", runRoot, resolvedTopLevel, ErrWorktreeReplaced)
	}

	commonDir, err := runGit(ctx, runRoot, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", err
	}
	resolvedCommonDir, err := resolveGitPath(runRoot, strings.TrimSpace(commonDir))
	if err != nil {
		return "", err
	}

	sourceCommonDir, err := runGit(ctx, m.sourceRepo, "rev-parse", "--git-common-dir")
	if err != nil {
		return "", err
	}
	resolvedSourceCommonDir, err := resolveGitPath(m.sourceRepo, strings.TrimSpace(sourceCommonDir))
	if err != nil {
		return "", err
	}

	if resolvedCommonDir != resolvedSourceCommonDir {
		return "", fmt.Errorf("worktree: %s's git-common-dir does not match %s's own: %w", runRoot, m.sourceRepo, ErrWorktreeReplaced)
	}
	return resolvedRunRoot, nil
}

// resolveGitPath resolves a path git rev-parse reported relative to
// dir (git-common-dir can be relative or absolute, depending on
// platform and git version) into an absolute, symlink-resolved path.
func resolveGitPath(dir, reported string) (string, error) {
	p := reported
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", fmt.Errorf("worktree: resolve %s: %w", p, err)
	}
	return resolved, nil
}
