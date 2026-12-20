package engine

import (
	"os"
	"path/filepath"
	"testing"
)

// TestWorktreeReset_DiscardsUncommittedPastRecordedCommit proves
// resetWorktreeTo returns a worktree to exactly its recorded commit,
// discarding anything committed or uncommitted past it.
func TestWorktreeReset_DiscardsUncommittedPastRecordedCommit(t *testing.T) {
	dir := t.TempDir()
	if _, err := runGit(dir, "init", "-q"); err != nil {
		t.Fatalf("git init: %v", err)
	}
	if _, err := runGit(dir, "commit", "-q", "--allow-empty", "-m", "base"); err != nil {
		t.Fatalf("git commit base: %v", err)
	}
	base, err := runGit(dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse base: %v", err)
	}

	if _, err := runGit(dir, "commit", "-q", "--allow-empty", "-m", "past base"); err != nil {
		t.Fatalf("git commit past base: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "untracked.txt"), []byte("dirty"), 0o600); err != nil {
		t.Fatalf("write untracked file: %v", err)
	}

	if err := resetWorktreeTo(dir, base); err != nil {
		t.Fatalf("resetWorktreeTo: %v", err)
	}

	got, err := runGit(dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse after reset: %v", err)
	}
	if got != base {
		t.Errorf("HEAD = %s, want recorded base %s", got, base)
	}
	if _, err := os.Stat(filepath.Join(dir, "untracked.txt")); !os.IsNotExist(err) {
		t.Errorf("untracked.txt still present after reset: err = %v", err)
	}
}

func TestIsGitWorktree(t *testing.T) {
	plain := t.TempDir()
	if isGitWorktree(plain) {
		t.Errorf("isGitWorktree(%s) = true, want false for a plain directory", plain)
	}

	repo := t.TempDir()
	if _, err := runGit(repo, "init", "-q"); err != nil {
		t.Fatalf("git init: %v", err)
	}
	if !isGitWorktree(repo) {
		t.Errorf("isGitWorktree(%s) = false, want true for a git worktree", repo)
	}
}
