package scenario

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// isolateGitEnv points every git process a test starts away from the
// machine's real HOME, so a developer's own global or system git
// config can never change what a test observes, and sets up signing
// off unconditionally: GIT_CONFIG_GLOBAL replaces the global step
// with a known-empty file, GIT_CONFIG_NOSYSTEM skips the system step
// outright, and GIT_CONFIG_COUNT/KEY_0/VALUE_0 force
// commit.gpgsign=false for every git invocation in the test process,
// including this package's own, so a signing key configured on the
// host machine never makes a test commit hang or fail.
func isolateGitEnv(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)

	emptyConfig := filepath.Join(home, ".empty-gitconfig")
	if err := os.WriteFile(emptyConfig, nil, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", emptyConfig)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "commit.gpgsign")
	t.Setenv("GIT_CONFIG_VALUE_0", "false")
	unsetEnvForTest(t, "GIT_DIR")
	unsetEnvForTest(t, "GIT_WORK_TREE")
}

// unsetEnvForTest unsets key for the process, restoring whatever
// value (or absence) it had once the test ends.
func unsetEnvForTest(t *testing.T, key string) {
	t.Helper()
	prev, had := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatalf("Unsetenv %s: %v", key, err)
	}
	t.Cleanup(func() {
		if had {
			_ = os.Setenv(key, prev)
		} else {
			_ = os.Unsetenv(key)
		}
	})
}

// fixtureGit runs git args in dir, fatally failing the test on error,
// and returns its trimmed combined output. Used only to build and
// inspect test fixtures, never as part of the code under test.
func fixtureGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...) //nolint:gosec // test-only: fixed args, dir is t.TempDir()
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// initTestRepo makes a real, isolated git repo in t.TempDir() with one
// commit on branch "main" and a .gitignore listing "ignored.txt", and
// returns the repo directory and that commit's SHA.
func initTestRepo(t *testing.T) (repoDir, baseCommit string) {
	t.Helper()
	isolateGitEnv(t)
	repoDir = t.TempDir()

	fixtureGit(t, repoDir, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("test repo\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".gitignore"), []byte("ignored.txt\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	fixtureGit(t, repoDir, "add", "README.md", ".gitignore")
	fixtureGit(t, repoDir, "commit", "-q", "-m", "initial commit")
	return repoDir, fixtureGit(t, repoDir, "rev-parse", "HEAD")
}

func TestResolveCommit_UnknownCommitReturnsErrCommitNotFound(t *testing.T) {
	repoDir, _ := initTestRepo(t)
	ctx := context.Background()

	if _, err := resolveCommit(ctx, repoDir, "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"); !errors.Is(err, ErrCommitNotFound) {
		t.Errorf("resolveCommit error = %v, want ErrCommitNotFound", err)
	}
}

func TestResolveCommit_EmptyOrDashPrefixedIsErrCommitNotFound(t *testing.T) {
	repoDir, _ := initTestRepo(t)
	ctx := context.Background()

	for _, commit := range []string{"", "-oops"} {
		if _, err := resolveCommit(ctx, repoDir, commit); !errors.Is(err, ErrCommitNotFound) {
			t.Errorf("resolveCommit(%q) error = %v, want ErrCommitNotFound", commit, err)
		}
	}
}

func TestCreateHoldoutWorktree_ChecksOutDetachedAtResolvedCommit(t *testing.T) {
	repoDir, baseCommit := initTestRepo(t)
	ctx := context.Background()
	holdoutDir := t.TempDir()

	attemptDir, gitDir, err := createHoldoutWorktree(ctx, repoDir, holdoutDir, "run1", "attempt1", baseCommit, slog.Default())
	if err != nil {
		t.Fatalf("createHoldoutWorktree: %v", err)
	}
	if gitDir == "" {
		t.Error("gitDir is empty")
	}

	head := fixtureGit(t, attemptDir, "rev-parse", "HEAD")
	if head != baseCommit {
		t.Errorf("HEAD = %s, want %s", head, baseCommit)
	}

	cmd := exec.Command("git", "symbolic-ref", "-q", "HEAD") //nolint:gosec // fixed args, test-only
	cmd.Dir = attemptDir
	if err := cmd.Run(); err == nil {
		t.Error("symbolic-ref -q HEAD succeeded, want failure (expected detached HEAD)")
	}
}

func TestCreateHoldoutWorktree_ExistingAttemptPathReturnsErrWorktreeExists(t *testing.T) {
	repoDir, baseCommit := initTestRepo(t)
	ctx := context.Background()
	holdoutDir := t.TempDir()

	runDir := filepath.Join(holdoutDir, "run1")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	attemptPath := filepath.Join(runDir, "attempt1")
	if err := os.MkdirAll(attemptPath, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	marker := filepath.Join(attemptPath, "marker.txt")
	if err := os.WriteFile(marker, []byte("marker\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	if _, _, err := createHoldoutWorktree(ctx, repoDir, holdoutDir, "run1", "attempt1", baseCommit, slog.Default()); !errors.Is(err, ErrWorktreeExists) {
		t.Errorf("createHoldoutWorktree error = %v, want ErrWorktreeExists", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("marker file gone: %v", err)
	}
}

func TestCreateHoldoutWorktree_HooksAreDisabled(t *testing.T) {
	repoDir, baseCommit := initTestRepo(t)
	ctx := context.Background()
	holdoutDir := t.TempDir()

	hooksDir := filepath.Join(repoDir, ".git", "hooks")
	hookPath := filepath.Join(hooksDir, "post-checkout")
	if err := os.WriteFile(hookPath, []byte("#!/bin/sh\necho fired > .hook-fired\n"), 0o700); err != nil { //nolint:gosec // test fixture hook script, must be executable
		t.Fatalf("WriteFile hook: %v", err)
	}

	attemptDir, _, err := createHoldoutWorktree(ctx, repoDir, holdoutDir, "run1", "attempt1", baseCommit, slog.Default())
	if err != nil {
		t.Fatalf("createHoldoutWorktree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(attemptDir, ".hook-fired")); err == nil {
		t.Error("hook fired despite core.hooksPath=/dev/null")
	}

	// Negative control: the same hook, checked out a second way without
	// the override, does fire - proving the hook would otherwise have run.
	otherDir := filepath.Join(holdoutDir, "control")
	fixtureGit(t, repoDir, "worktree", "add", "--detach", otherDir, baseCommit)
	if _, err := os.Stat(filepath.Join(otherDir, ".hook-fired")); err != nil {
		t.Errorf(".hook-fired missing in control worktree, hook did not fire as expected: %v", err)
	}
}

func TestResetWorktree_RestoresTrackedDeletesUntrackedKeepsIgnored(t *testing.T) {
	repoDir, baseCommit := initTestRepo(t)
	ctx := context.Background()
	holdoutDir := t.TempDir()

	attemptDir, gitDir, err := createHoldoutWorktree(ctx, repoDir, holdoutDir, "run1", "attempt1", baseCommit, slog.Default())
	if err != nil {
		t.Fatalf("createHoldoutWorktree: %v", err)
	}

	readmePath := filepath.Join(attemptDir, "README.md")
	if err := os.WriteFile(readmePath, []byte("dirtied\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	strayPath := filepath.Join(attemptDir, "stray.txt")
	if err := os.WriteFile(strayPath, []byte("stray\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	ignoredPath := filepath.Join(attemptDir, "ignored.txt")
	if err := os.WriteFile(ignoredPath, []byte("ignored\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	if err := resetWorktree(ctx, gitDir, attemptDir, baseCommit); err != nil {
		t.Fatalf("resetWorktree: %v", err)
	}

	data, err := os.ReadFile(readmePath) //nolint:gosec // test-only, path built from t.TempDir()
	if err != nil {
		t.Fatalf("ReadFile README: %v", err)
	}
	if string(data) != "test repo\n" {
		t.Errorf("README.md = %q, want restored content", data)
	}
	if _, err := os.Stat(strayPath); !os.IsNotExist(err) {
		t.Errorf("stray.txt still present (err=%v), want removed", err)
	}
	if _, err := os.Stat(ignoredPath); err != nil {
		t.Errorf("ignored.txt missing, want kept: %v", err)
	}
}

func TestResetWorktree_LeavesSourceBranchesAlone(t *testing.T) {
	repoDir, _ := initTestRepo(t)
	olderCommit := fixtureGit(t, repoDir, "rev-parse", "HEAD")
	fixtureGit(t, repoDir, "branch", "feature", olderCommit)

	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("second\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	fixtureGit(t, repoDir, "add", "README.md")
	fixtureGit(t, repoDir, "commit", "-q", "-m", "second commit")
	newerCommit := fixtureGit(t, repoDir, "rev-parse", "HEAD")

	ctx := context.Background()
	holdoutDir := t.TempDir()
	attemptDir, gitDir, err := createHoldoutWorktree(ctx, repoDir, holdoutDir, "run1", "attempt1", newerCommit, slog.Default())
	if err != nil {
		t.Fatalf("createHoldoutWorktree: %v", err)
	}

	fixtureGit(t, attemptDir, "checkout", "-q", "feature")
	if err := os.WriteFile(filepath.Join(attemptDir, "README.md"), []byte("dirtied on feature\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	if err := resetWorktree(ctx, gitDir, attemptDir, newerCommit); err != nil {
		t.Fatalf("resetWorktree: %v", err)
	}

	head := fixtureGit(t, attemptDir, "rev-parse", "HEAD")
	if head != newerCommit {
		t.Errorf("HEAD = %s, want %s", head, newerCommit)
	}
	cmd := exec.Command("git", "symbolic-ref", "-q", "HEAD") //nolint:gosec // fixed args, test-only
	cmd.Dir = attemptDir
	if err := cmd.Run(); err == nil {
		t.Error("HEAD is on a branch, want detached")
	}

	featureTip := fixtureGit(t, repoDir, "rev-parse", "feature")
	if featureTip != olderCommit {
		t.Errorf("branch feature moved to %s, want unchanged at %s", featureTip, olderCommit)
	}
}

func TestResetWorktree_DoesNotTouchEnclosingRepository(t *testing.T) {
	repoDir, baseCommit := initTestRepo(t)
	ctx := context.Background()

	outerRepoDir := t.TempDir()
	fixtureGit(t, outerRepoDir, "init", "-q", "-b", "main")
	outerFile := filepath.Join(outerRepoDir, "outer.txt")
	if err := os.WriteFile(outerFile, []byte("committed\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	fixtureGit(t, outerRepoDir, "add", "outer.txt")
	fixtureGit(t, outerRepoDir, "commit", "-q", "-m", "outer commit")
	if err := os.WriteFile(outerFile, []byte("uncommitted change\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	holdoutDir := filepath.Join(outerRepoDir, "holdout-worktrees")
	attemptDir, gitDir, err := createHoldoutWorktree(ctx, repoDir, holdoutDir, "run1", "attempt1", baseCommit, slog.Default())
	if err != nil {
		t.Fatalf("createHoldoutWorktree: %v", err)
	}

	if err := os.Remove(filepath.Join(attemptDir, ".git")); err != nil {
		t.Fatalf("Remove .git file: %v", err)
	}

	if err := resetWorktree(ctx, gitDir, attemptDir, baseCommit); err != nil {
		t.Fatalf("resetWorktree: %v", err)
	}

	data, err := os.ReadFile(outerFile) //nolint:gosec // test-only, path built from t.TempDir()
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(data) != "uncommitted change\n" {
		t.Errorf("outer.txt = %q, want unchanged uncommitted content (enclosing repository must not be touched)", data)
	}
}

func TestRemoveHoldoutWorktree_RemovesDirtyWorktreeAndDeregisters(t *testing.T) {
	repoDir, baseCommit := initTestRepo(t)
	ctx := context.Background()
	holdoutDir := t.TempDir()

	attemptDir, _, err := createHoldoutWorktree(ctx, repoDir, holdoutDir, "run1", "attempt1", baseCommit, slog.Default())
	if err != nil {
		t.Fatalf("createHoldoutWorktree: %v", err)
	}
	if err := os.WriteFile(filepath.Join(attemptDir, "README.md"), []byte("dirty\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.WriteFile(filepath.Join(attemptDir, "untracked.txt"), []byte("untracked\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	if err := removeHoldoutWorktree(repoDir, attemptDir); err != nil {
		t.Fatalf("removeHoldoutWorktree: %v", err)
	}

	if _, err := os.Stat(attemptDir); !os.IsNotExist(err) {
		t.Errorf("attemptDir still exists (err=%v)", err)
	}
	listing := fixtureGit(t, repoDir, "worktree", "list", "--porcelain")
	if strings.Contains(listing, attemptDir) {
		t.Errorf("worktree listing still mentions %s:\n%s", attemptDir, listing)
	}
}

func TestRemoveHoldoutWorktree_ReportsFailure(t *testing.T) {
	repoDir, baseCommit := initTestRepo(t)
	ctx := context.Background()
	holdoutDir := t.TempDir()

	attemptDir, _, err := createHoldoutWorktree(ctx, repoDir, holdoutDir, "run1", "attempt1", baseCommit, slog.Default())
	if err != nil {
		t.Fatalf("createHoldoutWorktree: %v", err)
	}

	renamedRepoDir := repoDir + "-renamed"
	if err := os.Rename(repoDir, renamedRepoDir); err != nil {
		t.Fatalf("Rename: %v", err)
	}

	if err := removeHoldoutWorktree(repoDir, attemptDir); err == nil {
		t.Error("removeHoldoutWorktree error = nil, want non-nil (source repo was renamed away)")
	}
}
