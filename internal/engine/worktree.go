package engine

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// runGit is a line-for-line adaptation of spike/dbos/worktree.go's own
// runGit, duplicated here rather than imported: internal/engine must
// never import spike/ (AC8).
func runGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...) //nolint:gosec // dir is a caller-controlled worktree path, never external input
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=onrise-engine", "GIT_AUTHOR_EMAIL=onrise-engine@example.invalid",
		"GIT_COMMITTER_NAME=onrise-engine", "GIT_COMMITTER_EMAIL=onrise-engine@example.invalid",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %v: %w: %s", args, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

// isGitWorktree reports whether dir is the top level of a git worktree,
// so runStep can skip resetWorktreeTo for a plain directory (a fake
// Executor's WorkDir in a unit test never needs a worktree reset: the
// reset is only meaningful once a real git worktree exists).
func isGitWorktree(dir string) bool {
	out, err := runGit(dir, "rev-parse", "--is-inside-work-tree")
	return err == nil && out == "true"
}

// resetWorktreeTo discards anything uncommitted and anything committed
// past commit, returning dir to exactly that commit. Ported from
// spike/dbos/worktree.go's resetWorktreeTo, dropping its confineToHome
// safety check's dependency on a harness.Env-shaped home: the caller
// (runStep) only ever passes this engine's own recorded WorkDir for the
// attempt, never external input.
func resetWorktreeTo(dir, commit string) error {
	if commit == "" {
		return nil
	}
	if _, err := runGit(dir, "reset", "--hard", commit); err != nil {
		return err
	}
	_, err := runGit(dir, "clean", "-fd")
	return err
}
