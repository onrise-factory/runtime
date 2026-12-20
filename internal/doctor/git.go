package doctor

import (
	"context"

	"github.com/onrise-factory/runtime/internal/worktree"
)

// checkGit reports whether git is installed and at or above
// worktree.MinGitVersion. The version check runs once, through this
// package's own process-group-protected exec seam (runVersion): a git
// wrapper that forks a child (e.g. a shim script) is then killed as a
// whole on timeout, which worktree's own internal, unprotected exec
// call would not be. worktree.VersionAtLeast reuses worktree's own
// parser and comparator, so there is still only one git-version
// parser in the codebase. Every path below uses a fixed message, the
// extracted version token, or both — never the raw command output or
// an error that might embed it (worktree.VersionAtLeast's own error
// does, since it names the unparseable text).
func checkGit(ctx context.Context) Check {
	version, err := runVersion(ctx, "git", "--version")
	if err != nil {
		return Check{"git", FAIL, "git not found or did not respond; fix: install git " + worktree.MinGitVersion + " or newer"}
	}

	ok, err := worktree.VersionAtLeast(version, worktree.MinGitVersion)
	if err != nil {
		return Check{"git", FAIL, "could not determine the installed git version (" + extractVersionToken(version) + "); fix: install git " + worktree.MinGitVersion + " or newer"}
	}
	if !ok {
		return Check{"git", FAIL, "installed " + extractVersionToken(version) + " is older than the minimum supported " + worktree.MinGitVersion + "; fix: upgrade git to " + worktree.MinGitVersion + " or newer"}
	}

	return Check{"git", OK, extractVersionToken(version) + " (minimum " + worktree.MinGitVersion + ")"}
}
