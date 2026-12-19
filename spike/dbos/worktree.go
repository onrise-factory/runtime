package dbos

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// isNotExist reports whether err is an os.ErrNotExist, named here (rather
// than calling os.IsNotExist/errors.Is at each call site) only so call
// sites read the same whether the check is about a file or, in Resume, the
// absence of commits.json.
func isNotExist(err error) bool {
	return errors.Is(err, os.ErrNotExist)
}

// runGit is a line-for-line adaptation of
// spike/harness/stub/common.go's runGit: stub is an internal package of
// P0-05, not meant to be imported from spike/dbos (design.md's package
// layout note), so its small git-worktree helpers are duplicated here
// rather than shared.
func runGit(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...) //nolint:gosec // dir is a harness-controlled worktree path, never external input
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=fakeagent", "GIT_AUTHOR_EMAIL=fakeagent@example.invalid",
		"GIT_COMMITTER_NAME=fakeagent", "GIT_COMMITTER_EMAIL=fakeagent@example.invalid",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %v: %w: %s", args, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

// initWorktreeRepo makes dir a git repo with one (possibly empty) commit,
// so there is always a real base commit to record.
func initWorktreeRepo(dir string) (string, error) {
	if _, err := runGit(dir, "init", "-q"); err != nil {
		return "", err
	}
	if _, err := runGit(dir, "commit", "-q", "--allow-empty", "-m", "base"); err != nil {
		return "", err
	}
	return runGit(dir, "rev-parse", "HEAD")
}

// commitWorktree commits every change currently in dir and returns the new
// commit, leaving the worktree clean.
func commitWorktree(dir, msg string) (string, error) {
	if _, err := runGit(dir, "add", "-A"); err != nil {
		return "", err
	}
	if _, err := runGit(dir, "commit", "-q", "--allow-empty", "-m", msg); err != nil {
		return "", err
	}
	return runGit(dir, "rev-parse", "HEAD")
}

// confineToHome refuses unless dir -- resolved through any symlinks --
// sits strictly inside home and is itself a git worktree's toplevel, same
// safety check spike/harness/stub's own resetWorktreeTo uses before
// running destructive git commands.
func confineToHome(dir, home string) error {
	resolvedDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return fmt.Errorf("resolving worktree path %s: %w", dir, err)
	}
	resolvedHome, err := filepath.EvalSymlinks(home)
	if err != nil {
		return fmt.Errorf("resolving home path %s: %w", home, err)
	}

	rel, err := filepath.Rel(resolvedHome, resolvedDir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("refusing to reset worktree %s: not strictly inside home %s", dir, home)
	}

	toplevel, err := runGit(resolvedDir, "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("resolving git toplevel of %s: %w", dir, err)
	}
	resolvedToplevel, err := filepath.EvalSymlinks(toplevel)
	if err != nil {
		return fmt.Errorf("resolving git toplevel path %s: %w", toplevel, err)
	}
	if resolvedToplevel != resolvedDir {
		return fmt.Errorf("refusing to reset worktree %s: git toplevel %s is not the worktree itself", dir, resolvedToplevel)
	}
	return nil
}

// resetWorktreeTo discards anything uncommitted and anything committed
// past commit, returning dir to exactly that commit (rule 3 of
// docs/MVP/tasks.md "Reconciling external effects").
func resetWorktreeTo(dir, home, commit string) error {
	if err := confineToHome(dir, home); err != nil {
		return err
	}
	if _, err := runGit(dir, "reset", "--hard", commit); err != nil {
		return err
	}
	_, err := runGit(dir, "clean", "-fd")
	return err
}
