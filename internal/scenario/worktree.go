package scenario

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// ErrCommitNotFound is wrapped into the error Evaluate returns when
// Params.Commit does not resolve to a commit in the source repository.
var ErrCommitNotFound = errors.New("scenario: commit not found")

// ErrWorktreeExists is wrapped into the error Evaluate returns when
// ONRISE_HOME/holdout-worktrees/<run>/<attempt> already exists, in
// any form. It is never reused or removed to make room; no git
// command runs when this error fires.
var ErrWorktreeExists = errors.New("scenario: holdout worktree path already exists")

// ErrWorktreeVanished is wrapped into the error Evaluate returns when
// the holdout worktree directory is missing, or is no longer a
// directory, once Evaluate starts removing it — for example because a
// case's own command moved or deleted it. This package cannot stop a
// case's command from relocating the worktree's files, but it must
// never report a clean result once it can no longer confirm they are
// where it put them.
var ErrWorktreeVanished = errors.New("scenario: holdout worktree directory vanished before cleanup")

// removeTimeout bounds removeHoldoutWorktree's own internal context,
// built fresh rather than taking the caller's ctx, so cleanup still
// runs to completion when the caller's own ctx is already cancelled.
const removeTimeout = 30 * time.Second

// gitResult joins ctx's own error into a command failure if ctx was
// cancelled, so errors.Is(result, ctx.Err()) holds; otherwise it
// returns a plain wrapped error.
func gitResult(ctx context.Context, out []byte, args []string, err error) (string, error) {
	if err == nil {
		return string(out), nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return "", errors.Join(ctxErr, fmt.Errorf("scenario: git %v: %w: %s", args, err, out))
	}
	return "", fmt.Errorf("scenario: git %v: %w: %s", args, err, out)
}

// runGit runs git -c core.hooksPath=/dev/null -C dir args... and
// returns its combined output. Every git command this package runs
// goes through this function (or runGitWorktree below), so hooks are
// always disabled: a hook in the source repository must never change
// the code being graded.
func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	fullArgs := append([]string{"-c", "core.hooksPath=/dev/null", "-C", dir}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...) //nolint:gosec // dir and args are package-internal values, never raw user input
	out, err := cmd.CombinedOutput()
	return gitResult(ctx, out, args, err)
}

// runGitWorktree runs git -c core.hooksPath=/dev/null --git-dir=gitDir
// --work-tree=workTree args..., never "git -C <dir>": if a case's own
// command deleted or replaced the worktree's .git file, -C would
// search parent directories and could reach an unrelated enclosing
// repository, which explicit --git-dir/--work-tree never does.
func runGitWorktree(ctx context.Context, cwd, gitDir, workTree string, args ...string) (string, error) {
	fullArgs := append([]string{"-c", "core.hooksPath=/dev/null", "--git-dir=" + gitDir, "--work-tree=" + workTree}, args...)
	cmd := exec.CommandContext(ctx, "git", fullArgs...) //nolint:gosec // cwd, gitDir, workTree and args are package-internal values, never raw user input
	cmd.Dir = cwd
	out, err := cmd.CombinedOutput()
	return gitResult(ctx, out, args, err)
}

// resolveCommit resolves commit to a full commit SHA in sourceRepo.
// commit empty or starting with "-" is rejected before git runs.
func resolveCommit(ctx context.Context, sourceRepo, commit string) (string, error) {
	if commit == "" || strings.HasPrefix(commit, "-") {
		return "", fmt.Errorf("scenario: invalid commit %q: %w", commit, ErrCommitNotFound)
	}
	out, err := runGit(ctx, sourceRepo, "rev-parse", "--verify", commit+"^{commit}")
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", err
		}
		return "", fmt.Errorf("scenario: resolve commit %q: %w: %w", commit, err, ErrCommitNotFound)
	}
	return strings.TrimSpace(out), nil
}

// createHoldoutWorktree creates a detached git worktree for run's
// attempt at holdoutWorktreesDir/run/attempt, checked out at
// resolvedCommit, and returns its path, its own git directory (for
// resetWorktree's explicit --git-dir use), and an os.FileInfo
// identifying the attempt directory it created (for Evaluate to
// confirm, later, that a path still names that same directory). An
// existing entry at the attempt path, in any form, is
// ErrWorktreeExists; no git command runs in that case.
func createHoldoutWorktree(ctx context.Context, sourceRepo, holdoutWorktreesDir, run, attempt, resolvedCommit string, logger *slog.Logger) (attemptDir, gitDir string, attemptInfo os.FileInfo, err error) {
	if err := validateComponent(run); err != nil {
		return "", "", nil, err
	}
	if err := validateComponent(attempt); err != nil {
		return "", "", nil, err
	}

	runDir := filepath.Join(holdoutWorktreesDir, run)
	if err := ensureDirNoSymlink(runDir, logger); err != nil {
		return "", "", nil, err
	}

	attemptPath := filepath.Join(runDir, attempt)
	if _, statErr := os.Lstat(attemptPath); statErr == nil {
		return "", "", nil, fmt.Errorf("scenario: %s already exists: %w", attemptPath, ErrWorktreeExists)
	} else if !errors.Is(statErr, fs.ErrNotExist) {
		return "", "", nil, fmt.Errorf("scenario: lstat %s: %w", attemptPath, statErr)
	}

	// From here on, "git worktree add" has started: every return below
	// must either carry a confirmed attemptInfo or have gone through
	// cleanupAfterFailedCreate first — including the final os.Lstat,
	// so that even something else moving or removing the directory
	// right after git is done with it is still cleaned up here, not
	// left for a caller that has not yet registered its own cleanup.
	if _, err := runGit(ctx, sourceRepo, "worktree", "add", "--detach", attemptPath, resolvedCommit); err != nil {
		return "", "", nil, cleanupAfterFailedCreate(sourceRepo, attemptPath, err)
	}

	head, err := runGit(ctx, attemptPath, "rev-parse", "HEAD")
	if err != nil {
		return "", "", nil, cleanupAfterFailedCreate(sourceRepo, attemptPath, err)
	}
	head = strings.TrimSpace(head)
	if head != resolvedCommit {
		mismatch := fmt.Errorf("scenario: worktree %s HEAD is %s, not the resolved commit %s", attemptPath, head, resolvedCommit)
		return "", "", nil, cleanupAfterFailedCreate(sourceRepo, attemptPath, mismatch)
	}

	gitDirOut, err := runGit(ctx, attemptPath, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return "", "", nil, cleanupAfterFailedCreate(sourceRepo, attemptPath, err)
	}

	info, statErr := os.Lstat(attemptPath)
	if statErr != nil {
		return "", "", nil, cleanupAfterFailedCreate(sourceRepo, attemptPath, fmt.Errorf("scenario: lstat %s: %w", attemptPath, statErr))
	}
	return attemptPath, strings.TrimSpace(gitDirOut), info, nil
}

// cleanupAfterFailedCreate removes attemptPath after a createHoldoutWorktree
// step failed partway through, joining a cleanup failure to cause rather
// than replacing it.
func cleanupAfterFailedCreate(sourceRepo, attemptPath string, cause error) error {
	if rmErr := removeHoldoutWorktree(sourceRepo, attemptPath); rmErr != nil {
		return errors.Join(cause, rmErr)
	}
	return cause
}

// resetWorktree restores attemptDir's tracked files to resolvedCommit
// and removes untracked, non-ignored files, leaving ignored files
// alone and every branch in the source repository untouched. It
// always uses the worktree's own recorded gitDir via
// --git-dir/--work-tree, never "git -C attemptDir".
func resetWorktree(ctx context.Context, gitDir, attemptDir, resolvedCommit string) error {
	if _, err := runGitWorktree(ctx, attemptDir, gitDir, attemptDir, "checkout", "--force", "--detach", resolvedCommit); err != nil {
		return err
	}
	if _, err := runGitWorktree(ctx, attemptDir, gitDir, attemptDir, "clean", "-ffd"); err != nil {
		return err
	}
	return nil
}

// removeHoldoutWorktree removes attemptDir and prunes sourceRepo's
// worktree administrative entries. attemptDir need not exist:
// os.RemoveAll is a no-op on a missing path, so this also safely
// tolerates cleaning up after a worktree that was never created. It
// takes no context.Context: it always builds its own, bounded by
// removeTimeout, so cleanup still runs to completion when the
// caller's own ctx is already cancelled.
func removeHoldoutWorktree(sourceRepo, attemptDir string) error {
	if err := os.RemoveAll(attemptDir); err != nil {
		return fmt.Errorf("scenario: remove %s: %w", attemptDir, err)
	}
	return pruneWorktrees(sourceRepo)
}

// pruneWorktrees runs "git worktree prune" in sourceRepo, deregistering
// any worktree whose directory is gone, with its own removeTimeout-bounded
// context so it still runs after the caller's own ctx is cancelled.
func pruneWorktrees(sourceRepo string) error {
	ctx, cancel := context.WithTimeout(context.Background(), removeTimeout)
	defer cancel()
	if _, err := runGit(ctx, sourceRepo, "worktree", "prune"); err != nil {
		return err
	}
	return nil
}
