package doctor

import (
	"context"

	"github.com/onrise-factory/runtime/internal/worktree"
)

// checkGit reports whether git is installed and at or above
// worktree.MinGitVersion, reusing worktree.CheckGitVersion for the
// version gate rather than re-implementing it.
func checkGit(ctx context.Context) Check {
	gitCtx, cancel := context.WithTimeout(ctx, cmdTimeout)
	defer cancel()
	if err := worktree.CheckGitVersion(gitCtx); err != nil {
		return Check{"git", FAIL, err.Error() + "; fix: upgrade git to " + worktree.MinGitVersion + " or newer, or install it if missing"}
	}

	version, _ := runVersion(ctx, "git", "--version")
	return Check{"git", OK, version + " (minimum " + worktree.MinGitVersion + ")"}
}
