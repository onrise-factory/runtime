package worktree

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// initTestRepo makes a real git repo in t.TempDir() with one commit on
// branch "main" (pinned explicitly, not relying on the host's
// init.defaultBranch) and returns its directory and that commit's SHA.
func initTestRepo(t *testing.T) (repoDir, baseCommit string) {
	t.Helper()
	repoDir = t.TempDir()
	ctx := context.Background()

	if _, err := runGit(ctx, repoDir, "init", "-b", "main"); err != nil {
		t.Fatalf("git init: %v", err)
	}
	readme := filepath.Join(repoDir, "README.md")
	if err := os.WriteFile(readme, []byte("test repo\n"), 0o600); err != nil {
		t.Fatalf("write README: %v", err)
	}
	if _, err := runGit(ctx, repoDir, "add", "README.md"); err != nil {
		t.Fatalf("git add: %v", err)
	}
	if _, err := runGit(ctx, repoDir, "commit", "-m", "initial commit"); err != nil {
		t.Fatalf("git commit: %v", err)
	}
	head, err := runGit(ctx, repoDir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("git rev-parse HEAD: %v", err)
	}
	return repoDir, strings.TrimSpace(head)
}

func TestNew_CreatesWorktreesDirAtMode0700(t *testing.T) {
	root := t.TempDir()

	m, err := New("/does/not/matter/yet", WithRoot(root))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if m == nil {
		t.Fatal("New returned nil Manager")
	}

	worktreesDir := filepath.Join(root, "worktrees")
	info, err := os.Stat(worktreesDir)
	if err != nil {
		t.Fatalf("stat %s: %v", worktreesDir, err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Errorf("worktrees dir mode = %o, want %o", got, 0o700)
	}
}

func TestCreate_FreshWorktree(t *testing.T) {
	repoDir, baseCommit := initTestRepo(t)
	m, err := New(repoDir, WithRoot(t.TempDir()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx := context.Background()
	commit, err := m.Create(ctx, "run-1", "main")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if len(commit) != 40 {
		t.Errorf("commit length = %d, want 40 (commit %q)", len(commit), commit)
	}
	if commit != baseCommit {
		t.Errorf("commit = %s, want %s", commit, baseCommit)
	}

	runRoot := filepath.Join(m.worktreeDir, "run-1")
	if _, err := os.Stat(runRoot); err != nil {
		t.Fatalf("stat %s: %v", runRoot, err)
	}

	head, err := runGit(ctx, runRoot, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse HEAD in worktree: %v", err)
	}
	if strings.TrimSpace(head) != commit {
		t.Errorf("worktree HEAD = %s, want %s", strings.TrimSpace(head), commit)
	}

	branch, err := runGit(ctx, runRoot, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse --abbrev-ref HEAD: %v", err)
	}
	if strings.TrimSpace(branch) != "onrise/run-1" {
		t.Errorf("branch = %s, want onrise/run-1", strings.TrimSpace(branch))
	}
}

func TestCreate_IdempotentSameBase(t *testing.T) {
	repoDir, _ := initTestRepo(t)
	m, err := New(repoDir, WithRoot(t.TempDir()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	ctx := context.Background()
	commit1, err := m.Create(ctx, "run-1", "main")
	if err != nil {
		t.Fatalf("Create (first): %v", err)
	}
	commit2, err := m.Create(ctx, "run-1", "main")
	if err != nil {
		t.Fatalf("Create (second): %v", err)
	}
	if commit1 != commit2 {
		t.Errorf("commit1 = %s, commit2 = %s, want equal", commit1, commit2)
	}

	entries, err := os.ReadDir(m.worktreeDir)
	if err != nil {
		t.Fatalf("read worktree dir: %v", err)
	}
	count := 0
	for _, e := range entries {
		if e.Name() == "run-1" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("worktree dir entries named run-1 = %d, want 1", count)
	}
}

func TestCreate_DifferentBaseIsError(t *testing.T) {
	repoDir, baseCommit := initTestRepo(t)
	ctx := context.Background()

	if _, err := runGit(ctx, repoDir, "checkout", "-b", "other"); err != nil {
		t.Fatalf("checkout other: %v", err)
	}
	extra := filepath.Join(repoDir, "extra.txt")
	if err := os.WriteFile(extra, []byte("extra\n"), 0o600); err != nil {
		t.Fatalf("write extra: %v", err)
	}
	if _, err := runGit(ctx, repoDir, "add", "extra.txt"); err != nil {
		t.Fatalf("add extra: %v", err)
	}
	if _, err := runGit(ctx, repoDir, "commit", "-m", "extra commit"); err != nil {
		t.Fatalf("commit extra: %v", err)
	}
	if _, err := runGit(ctx, repoDir, "checkout", "main"); err != nil {
		t.Fatalf("checkout main: %v", err)
	}

	m, err := New(repoDir, WithRoot(t.TempDir()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if _, err := m.Create(ctx, "run-1", "main"); err != nil {
		t.Fatalf("Create (main): %v", err)
	}

	if _, err := m.Create(ctx, "run-1", "other"); !errors.Is(err, ErrBaseMismatch) {
		t.Errorf("Create (other) error = %v, want errors.Is(err, ErrBaseMismatch)", err)
	}

	runRoot := filepath.Join(m.worktreeDir, "run-1")
	head, err := runGit(ctx, runRoot, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse HEAD: %v", err)
	}
	if strings.TrimSpace(head) != baseCommit {
		t.Errorf("worktree HEAD = %s, want unchanged %s", strings.TrimSpace(head), baseCommit)
	}
}

func TestStatus_CleanAfterCreate(t *testing.T) {
	repoDir, _ := initTestRepo(t)
	m, err := New(repoDir, WithRoot(t.TempDir()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if _, err := m.Create(ctx, "run-1", "main"); err != nil {
		t.Fatalf("Create: %v", err)
	}

	info, err := m.Status(ctx, "run-1")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if info.Status != StatusClean {
		t.Errorf("Status = %v, want %v", info.Status, StatusClean)
	}
	if len(info.Changed) != 0 || len(info.Untracked) != 0 {
		t.Errorf("Status info = %+v, want both slices empty", info)
	}
}

func TestStatus_DirtyListsChangedAndUntracked(t *testing.T) {
	repoDir, _ := initTestRepo(t)
	m, err := New(repoDir, WithRoot(t.TempDir()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if _, err := m.Create(ctx, "run-1", "main"); err != nil {
		t.Fatalf("Create: %v", err)
	}

	runRoot := filepath.Join(m.worktreeDir, "run-1")
	readme := filepath.Join(runRoot, "README.md")
	if err := os.WriteFile(readme, []byte("modified\n"), 0o600); err != nil {
		t.Fatalf("modify README: %v", err)
	}
	untracked := filepath.Join(runRoot, "new.txt")
	if err := os.WriteFile(untracked, []byte("new\n"), 0o600); err != nil {
		t.Fatalf("write new.txt: %v", err)
	}

	info, err := m.Status(ctx, "run-1")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if info.Status != StatusDirty {
		t.Errorf("Status = %v, want %v", info.Status, StatusDirty)
	}
	if !containsString(info.Changed, "README.md") {
		t.Errorf("Changed = %v, want to contain README.md", info.Changed)
	}
	if !containsString(info.Untracked, "new.txt") {
		t.Errorf("Untracked = %v, want to contain new.txt", info.Untracked)
	}
}

func TestStatus_MissingForNeverCreatedAndDeletedRun(t *testing.T) {
	repoDir, _ := initTestRepo(t)
	m, err := New(repoDir, WithRoot(t.TempDir()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()

	t.Run("never created", func(t *testing.T) {
		info, err := m.Status(ctx, "never-created")
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		if info.Status != StatusMissing {
			t.Errorf("Status = %v, want %v", info.Status, StatusMissing)
		}
	})

	t.Run("created then deleted externally", func(t *testing.T) {
		if _, err := m.Create(ctx, "run-2", "main"); err != nil {
			t.Fatalf("Create: %v", err)
		}
		runRoot := filepath.Join(m.worktreeDir, "run-2")
		if err := os.RemoveAll(runRoot); err != nil {
			t.Fatalf("RemoveAll: %v", err)
		}

		info, err := m.Status(ctx, "run-2")
		if err != nil {
			t.Fatalf("Status: %v", err)
		}
		if info.Status != StatusMissing {
			t.Errorf("Status = %v, want %v", info.Status, StatusMissing)
		}
	})
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
