package worktree

import (
	"context"
	"errors"
	"os"
	"os/exec"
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
	gitignore := filepath.Join(repoDir, ".gitignore")
	if err := os.WriteFile(gitignore, []byte("ignored.txt\n"), 0o600); err != nil {
		t.Fatalf("write .gitignore: %v", err)
	}
	if _, err := runGit(ctx, repoDir, "add", "README.md", ".gitignore"); err != nil {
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

func TestReset_RestoresCleanAtBase(t *testing.T) {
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
	if commit != baseCommit {
		t.Fatalf("commit = %s, want %s", commit, baseCommit)
	}

	runRoot := filepath.Join(m.worktreeDir, "run-1")

	// Modified tracked file.
	if err := os.WriteFile(filepath.Join(runRoot, "README.md"), []byte("modified\n"), 0o600); err != nil {
		t.Fatalf("modify README: %v", err)
	}
	// New untracked file.
	if err := os.WriteFile(filepath.Join(runRoot, "new.txt"), []byte("new\n"), 0o600); err != nil {
		t.Fatalf("write new.txt: %v", err)
	}
	// New git-ignored file.
	ignored := filepath.Join(runRoot, "ignored.txt")
	if err := os.WriteFile(ignored, []byte("ignored\n"), 0o600); err != nil {
		t.Fatalf("write ignored.txt: %v", err)
	}
	// One extra commit past the base.
	if _, err := runGit(ctx, runRoot, "commit", "--allow-empty", "-m", "extra"); err != nil {
		t.Fatalf("commit extra: %v", err)
	}

	if err := m.Reset(ctx, "run-1"); err != nil {
		t.Fatalf("Reset: %v", err)
	}

	info, err := m.Status(ctx, "run-1")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if info.Status != StatusClean {
		t.Errorf("Status after Reset = %v, want %v (%+v)", info.Status, StatusClean, info)
	}

	head, err := runGit(ctx, runRoot, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse HEAD: %v", err)
	}
	if strings.TrimSpace(head) != baseCommit {
		t.Errorf("HEAD after Reset = %s, want %s", strings.TrimSpace(head), baseCommit)
	}

	if _, err := os.Stat(ignored); !os.IsNotExist(err) {
		t.Errorf("ignored.txt still exists after Reset (stat err = %v), want removed", err)
	}
}

func TestRemove_DeletesDirectoryAndPrunes(t *testing.T) {
	repoDir, _ := initTestRepo(t)
	m, err := New(repoDir, WithRoot(t.TempDir()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if _, err := m.Create(ctx, "run-1", "main"); err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := m.Remove(ctx, "run-1"); err != nil {
		t.Fatalf("Remove: %v", err)
	}

	runRoot := filepath.Join(m.worktreeDir, "run-1")
	if _, err := os.Stat(runRoot); !os.IsNotExist(err) {
		t.Errorf("stat %s after Remove: err = %v, want os.IsNotExist", runRoot, err)
	}

	list, err := runGit(ctx, repoDir, "worktree", "list", "--porcelain")
	if err != nil {
		t.Fatalf("worktree list: %v", err)
	}
	if strings.Contains(list, runRoot) {
		t.Errorf("worktree list still mentions %s: %s", runRoot, list)
	}

	if _, err := os.Stat(filepath.Join(m.worktreeDir, metaDirName, "run-1.base")); !os.IsNotExist(err) {
		t.Errorf("recorded base still exists after Remove: err = %v", err)
	}
}

func TestRemove_SecondCallIsNotAnError(t *testing.T) {
	repoDir, _ := initTestRepo(t)
	m, err := New(repoDir, WithRoot(t.TempDir()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if _, err := m.Create(ctx, "run-1", "main"); err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := m.Remove(ctx, "run-1"); err != nil {
		t.Fatalf("Remove (first): %v", err)
	}
	if err := m.Remove(ctx, "run-1"); err != nil {
		t.Fatalf("Remove (second): %v, want nil", err)
	}
}

// TestCreate_IdempotentCallMakesNoSecondGitAdd is the stronger proof of
// AC2 deferred from Slice 3's directory-existence check: a fake git
// that proxies to the real binary but rejects a second "worktree add"
// proves the idempotent path runs no git command for it at all, not
// merely that the directory tree looks right afterward.
func TestCreate_IdempotentCallMakesNoSecondGitAdd(t *testing.T) {
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Skipf("no git on PATH to proxy: %v", err)
	}

	repoDir, _ := initTestRepo(t)
	m, err := New(repoDir, WithRoot(t.TempDir()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()

	logPath := filepath.Join(t.TempDir(), "git-calls.log")
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		t.Fatalf("create log file: %v", err)
	}
	fakeGitLoggingProxy(t, realGit, logPath)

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

	logData, err := os.ReadFile(logPath) //nolint:gosec // logPath is this test's own t.TempDir() path, not external input
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	addCount := strings.Count(string(logData), "worktree add")
	if addCount != 1 {
		t.Errorf("logged worktree add invocations = %d, want 1; log:\n%s", addCount, logData)
	}
}

// --- Round 1 fix: AC12's unsafe-root guarantee covers the configured
// root's protected dirs AND the environment's ONRISE_HOME protected
// dirs when they differ, and covers the worktree root itself
// (<root>/worktrees) as well as the run directory, both before any git
// command other than the version probe.

func TestCreate_RejectsRootUnderEnvScenarios(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ONRISE_HOME", home)
	scenariosDir := filepath.Join(home, "scenarios")
	if err := os.MkdirAll(scenariosDir, 0o700); err != nil {
		t.Fatalf("mkdir scenarios: %v", err)
	}
	root := filepath.Join(scenariosDir, "sub")

	repoDir, _ := initTestRepo(t)
	m, err := New(repoDir, WithRoot(root))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if _, err := m.Create(context.Background(), "run-env-scenarios", "main"); !errors.Is(err, ErrUnsafeRoot) {
		t.Errorf("Create error = %v, want errors.Is(err, ErrUnsafeRoot)", err)
	}
}

func TestCreate_RejectsRootUnderEnvKeys(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ONRISE_HOME", home)
	keysDir := filepath.Join(home, "keys")
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		t.Fatalf("mkdir keys: %v", err)
	}
	root := filepath.Join(keysDir, "sub")

	repoDir, _ := initTestRepo(t)
	m, err := New(repoDir, WithRoot(root))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if _, err := m.Create(context.Background(), "run-env-keys", "main"); !errors.Is(err, ErrUnsafeRoot) {
		t.Errorf("Create error = %v, want errors.Is(err, ErrUnsafeRoot)", err)
	}
}

func TestCreate_RejectsRootReachingEnvScenariosOnlyThroughSymlink(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ONRISE_HOME", home)
	scenariosDir := filepath.Join(home, "scenarios")
	if err := os.MkdirAll(scenariosDir, 0o700); err != nil {
		t.Fatalf("mkdir scenarios: %v", err)
	}
	linkParent := t.TempDir()
	link := filepath.Join(linkParent, "link")
	if err := os.Symlink(scenariosDir, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	root := filepath.Join(link, "sub")

	repoDir, _ := initTestRepo(t)
	m, err := New(repoDir, WithRoot(root))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if _, err := m.Create(context.Background(), "run-env-symlink", "main"); !errors.Is(err, ErrUnsafeRoot) {
		t.Errorf("Create error = %v, want errors.Is(err, ErrUnsafeRoot)", err)
	}
}

func TestCreate_RejectsWorktreesDirSymlinkToRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "scenarios"), 0o700); err != nil {
		t.Fatalf("mkdir scenarios: %v", err)
	}
	worktreesDir := filepath.Join(root, "worktrees")
	if err := os.Symlink(root, worktreesDir); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	repoDir, _ := initTestRepo(t)
	m, err := New(repoDir, WithRoot(root))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if _, err := m.Create(context.Background(), "run-worktrees-symlink-root", "main"); !errors.Is(err, ErrUnsafeRoot) {
		t.Errorf("Create error = %v, want errors.Is(err, ErrUnsafeRoot)", err)
	}
}

func TestCreate_RejectsWorktreesDirSymlinkIntoKeys(t *testing.T) {
	root := t.TempDir()
	keysDir := filepath.Join(root, "keys")
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		t.Fatalf("mkdir keys: %v", err)
	}
	worktreesDir := filepath.Join(root, "worktrees")
	if err := os.Symlink(keysDir, worktreesDir); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	repoDir, _ := initTestRepo(t)
	m, err := New(repoDir, WithRoot(root))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if _, err := m.Create(context.Background(), "run-worktrees-symlink-keys", "main"); !errors.Is(err, ErrUnsafeRoot) {
		t.Errorf("Create error = %v, want errors.Is(err, ErrUnsafeRoot)", err)
	}
}

func TestCreate_NormalLayoutUnderEnvHomeStillWorks(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ONRISE_HOME", home)

	repoDir, baseCommit := initTestRepo(t)
	m, err := New(repoDir, WithRoot(home))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	commit, err := m.Create(context.Background(), "run-normal-explicit-root", "main")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if commit != baseCommit {
		t.Errorf("commit = %s, want %s", commit, baseCommit)
	}

	runRoot := filepath.Join(home, "worktrees", "run-normal-explicit-root")
	if _, err := os.Stat(runRoot); err != nil {
		t.Errorf("stat %s: %v", runRoot, err)
	}
}

func TestCreate_DefaultEnvHomeLayoutStillWorks(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ONRISE_HOME", home)

	repoDir, baseCommit := initTestRepo(t)
	m, err := New(repoDir) // no WithRoot: resolves under $ONRISE_HOME
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	commit, err := m.Create(context.Background(), "run-default-env-home", "main")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if commit != baseCommit {
		t.Errorf("commit = %s, want %s", commit, baseCommit)
	}
}

func TestParsePorcelain_RenameRecordConsumesOrigPath(t *testing.T) {
	// Porcelain v1 -z: a rename/copy record is "XY PATH\0ORIG_PATH\0" —
	// the new path in the usual position, then one extra NUL-terminated
	// field holding the original path, which must be consumed and not
	// mistaken for a following "XY path" record.
	output := "R  new.txt\x00old.txt\x00?? extra.txt\x00"
	changed, untracked := parsePorcelain(output)
	if len(changed) != 1 || changed[0] != "new.txt" {
		t.Errorf("changed = %v, want exactly [new.txt]", changed)
	}
	if len(untracked) != 1 || untracked[0] != "extra.txt" {
		t.Errorf("untracked = %v, want exactly [extra.txt]", untracked)
	}
}

func TestParsePorcelain_CopyRecordConsumesOrigPath(t *testing.T) {
	output := "C  copy.txt\x00orig.txt\x00"
	changed, untracked := parsePorcelain(output)
	if len(changed) != 1 || changed[0] != "copy.txt" {
		t.Errorf("changed = %v, want exactly [copy.txt]", changed)
	}
	if len(untracked) != 0 {
		t.Errorf("untracked = %v, want empty", untracked)
	}
}

func TestParsePorcelain_DoesNotPanicOnShortRecord(t *testing.T) {
	// A record shorter than 3 bytes (malformed/truncated) must be
	// skipped defensively, never indexed into.
	output := "R\x00?\x00\x00"
	changed, untracked := parsePorcelain(output)
	if len(changed) != 0 || len(untracked) != 0 {
		t.Errorf("changed=%v untracked=%v, want both empty for malformed short records", changed, untracked)
	}
}

func TestParsePorcelain_PathsWithSpacesAndNewline(t *testing.T) {
	output := "?? with space.txt\x00?? weird\nname.txt\x00"
	_, untracked := parsePorcelain(output)
	if !containsString(untracked, "with space.txt") {
		t.Errorf("untracked = %v, want to contain 'with space.txt'", untracked)
	}
	if !containsString(untracked, "weird\nname.txt") {
		t.Errorf("untracked = %v, want to contain 'weird\\nname.txt'", untracked)
	}
}

func TestStatus_RenamedTrackedFileReportsNewPathOnly(t *testing.T) {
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

	if _, err := runGit(ctx, runRoot, "mv", "README.md", "renamed.md"); err != nil {
		t.Fatalf("git mv: %v", err)
	}

	info, err := m.Status(ctx, "run-1")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if info.Status != StatusDirty {
		t.Fatalf("Status = %v, want %v (%+v)", info.Status, StatusDirty, info)
	}
	if len(info.Changed) != 1 || info.Changed[0] != "renamed.md" {
		t.Errorf("Changed = %v, want exactly [renamed.md] (README.md is the rename's orig path, must be consumed)", info.Changed)
	}
	if len(info.Untracked) != 0 {
		t.Errorf("Untracked = %v, want empty", info.Untracked)
	}
}

// --- Review round 2 fixes ---

// Issue 2: validateRunID and the git-version gate must run before any
// filesystem change, in every exported method.

func TestCreate_OldGitMakesNoStateChange(t *testing.T) {
	repoDir, _ := initTestRepo(t)
	m, err := New(repoDir, WithRoot(t.TempDir()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	fakeGitOldVersion(t, "2.9.0")

	if _, err := m.Create(context.Background(), "run-old-git", "main"); !errors.Is(err, ErrGitVersionTooOld) {
		t.Errorf("Create error = %v, want ErrGitVersionTooOld", err)
	}

	runRoot := filepath.Join(m.worktreeDir, "run-old-git")
	if _, err := os.Stat(runRoot); !os.IsNotExist(err) {
		t.Errorf("worktree dir created despite old git: stat err = %v", err)
	}
	if _, err := os.Stat(metaPath(m.worktreeDir, "run-old-git")); !os.IsNotExist(err) {
		t.Errorf("base record written despite old git: stat err = %v", err)
	}
}

func TestStatus_OldGitReturnsErrorWithoutStateChange(t *testing.T) {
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
	metaBefore, err := os.ReadFile(metaPath(m.worktreeDir, "run-1")) //nolint:gosec // test's own t.TempDir() path
	if err != nil {
		t.Fatalf("read meta before: %v", err)
	}

	fakeGitOldVersion(t, "2.9.0")

	if _, err := m.Status(ctx, "run-1"); !errors.Is(err, ErrGitVersionTooOld) {
		t.Errorf("Status error = %v, want ErrGitVersionTooOld", err)
	}

	if _, err := os.Stat(runRoot); err != nil {
		t.Errorf("worktree dir gone after Status with old git: %v", err)
	}
	metaAfter, err := os.ReadFile(metaPath(m.worktreeDir, "run-1")) //nolint:gosec // test's own t.TempDir() path
	if err != nil {
		t.Fatalf("read meta after: %v", err)
	}
	if string(metaBefore) != string(metaAfter) {
		t.Errorf("recorded base changed: before=%q after=%q", metaBefore, metaAfter)
	}
}

func TestReset_OldGitLeavesWorktreeIntact(t *testing.T) {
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

	fakeGitOldVersion(t, "2.9.0")

	if err := m.Reset(ctx, "run-1"); !errors.Is(err, ErrGitVersionTooOld) {
		t.Errorf("Reset error = %v, want ErrGitVersionTooOld", err)
	}

	data, err := os.ReadFile(readme) //nolint:gosec // test's own t.TempDir() path
	if err != nil {
		t.Fatalf("read README after Reset attempt: %v", err)
	}
	if string(data) != "modified\n" {
		t.Errorf("README content = %q, want unchanged %q (Reset must not have run)", data, "modified\n")
	}
}

func TestRemove_OldGitLeavesWorktreeAndRecordIntact(t *testing.T) {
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

	fakeGitOldVersion(t, "2.9.0")

	if err := m.Remove(ctx, "run-1"); !errors.Is(err, ErrGitVersionTooOld) {
		t.Errorf("Remove error = %v, want ErrGitVersionTooOld", err)
	}

	if _, err := os.Stat(runRoot); err != nil {
		t.Errorf("worktree dir removed despite old git: %v", err)
	}
	if _, err := os.Stat(metaPath(m.worktreeDir, "run-1")); err != nil {
		t.Errorf("recorded base removed despite old git: %v", err)
	}
}

// Issue 3: Reset and Remove must refuse to act when the run directory
// is a symlink, or is not genuinely this run's own worktree of the
// source repository.

func TestReset_RejectsSubstitutedRunDirectory(t *testing.T) {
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
	if err := os.RemoveAll(runRoot); err != nil {
		t.Fatalf("remove real worktree: %v", err)
	}

	otherRepoDir := filepath.Join(t.TempDir(), "other-repo")
	if _, err := runGit(ctx, repoDir, "clone", repoDir, otherRepoDir); err != nil {
		t.Fatalf("clone other repo: %v", err)
	}
	sentinel := filepath.Join(otherRepoDir, "sentinel.txt")
	if err := os.WriteFile(sentinel, []byte("sentinel\n"), 0o600); err != nil {
		t.Fatalf("write sentinel: %v", err)
	}
	if err := os.Symlink(otherRepoDir, runRoot); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	if err := m.Reset(ctx, "run-1"); err == nil {
		t.Fatal("Reset on a substituted run directory: want error, got nil")
	}

	if _, err := os.Stat(sentinel); err != nil {
		t.Errorf("sentinel file removed from the substituted target (Reset ran clean against it): %v", err)
	}
}

func TestRemove_RejectsSubstitutedRunDirectory(t *testing.T) {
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
	if err := os.RemoveAll(runRoot); err != nil {
		t.Fatalf("remove real worktree: %v", err)
	}

	otherRepoDir := filepath.Join(t.TempDir(), "other-repo")
	if _, err := runGit(ctx, repoDir, "clone", repoDir, otherRepoDir); err != nil {
		t.Fatalf("clone other repo: %v", err)
	}
	if err := os.Symlink(otherRepoDir, runRoot); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	if err := m.Remove(ctx, "run-1"); err == nil {
		t.Fatal("Remove on a substituted run directory: want error, got nil")
	}

	info, err := os.Lstat(runRoot)
	if err != nil {
		t.Fatalf("lstat run directory after refused Remove: %v", err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("run directory entry is no longer a symlink")
	}
	if _, err := os.Stat(otherRepoDir); err != nil {
		t.Errorf("substituted target directory gone after refused Remove: %v", err)
	}
}

// Issue 5: the recorded-base sidecar must be validated as a 40-char
// hex SHA, and Create's idempotent path must confirm the worktree
// directory still exists and is genuinely this run's own worktree
// before trusting a recorded-base match.

func TestCreate_RejectsTamperedSidecar(t *testing.T) {
	repoDir, _ := initTestRepo(t)
	m, err := New(repoDir, WithRoot(t.TempDir()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if _, err := m.Create(ctx, "run-1", "main"); err != nil {
		t.Fatalf("Create: %v", err)
	}

	if err := os.WriteFile(metaPath(m.worktreeDir, "run-1"), []byte("not-a-sha"), 0o600); err != nil {
		t.Fatalf("tamper with sidecar: %v", err)
	}

	if _, err := m.Create(ctx, "run-1", "main"); err == nil {
		t.Fatal("Create with a tampered sidecar: want error, got nil")
	}
}

func TestReset_RejectsTamperedSidecar(t *testing.T) {
	repoDir, _ := initTestRepo(t)
	m, err := New(repoDir, WithRoot(t.TempDir()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	if _, err := m.Create(ctx, "run-1", "main"); err != nil {
		t.Fatalf("Create: %v", err)
	}

	// "HEAD" is a valid revision that `git reset --hard` would resolve
	// without error (a no-op here, since the worktree's HEAD already is
	// the base) — a tampered sidecar must be rejected on format alone,
	// not rely on git happening to fail to resolve it.
	if err := os.WriteFile(metaPath(m.worktreeDir, "run-1"), []byte("HEAD"), 0o600); err != nil {
		t.Fatalf("tamper with sidecar: %v", err)
	}

	if err := m.Reset(ctx, "run-1"); err == nil {
		t.Fatal("Reset with a tampered sidecar (\"HEAD\", not a 40-char SHA): want error, got nil")
	}
}

func TestReadRecordedBase_RejectsNonSHAContent(t *testing.T) {
	worktreesDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(worktreesDir, metaDirName), 0o700); err != nil {
		t.Fatalf("mkdir meta: %v", err)
	}
	if err := os.WriteFile(metaPath(worktreesDir, "run-1"), []byte("HEAD"), 0o600); err != nil {
		t.Fatalf("write sidecar: %v", err)
	}

	if _, _, err := readRecordedBase(worktreesDir, "run-1"); err == nil {
		t.Fatal("readRecordedBase with non-SHA content: want error, got nil")
	}
}

func TestCreate_IdempotentPathRejectsSubstitutedWorktree(t *testing.T) {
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
	if err := os.RemoveAll(runRoot); err != nil {
		t.Fatalf("remove real worktree: %v", err)
	}

	// otherRepoDir is a clone of repoDir, so it shares the same base
	// commit: a check that compared only the recorded SHA (or only the
	// substituted directory's own HEAD) against the request would be
	// fooled into reporting success.
	otherRepoDir := filepath.Join(t.TempDir(), "other-repo")
	if _, err := runGit(ctx, repoDir, "clone", repoDir, otherRepoDir); err != nil {
		t.Fatalf("clone other repo: %v", err)
	}
	if err := os.Symlink(otherRepoDir, runRoot); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	if _, err := m.Create(ctx, "run-1", "main"); err == nil {
		t.Fatal("Create (idempotent replay) on a substituted worktree: want error, got nil")
	}
}

func TestCreate_RepairsRecordedBaseWithMissingWorktree(t *testing.T) {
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
	if commit != baseCommit {
		t.Fatalf("commit = %s, want %s", commit, baseCommit)
	}

	runRoot := filepath.Join(m.worktreeDir, "run-1")
	if err := os.RemoveAll(runRoot); err != nil {
		t.Fatalf("remove worktree directory (record stays intact): %v", err)
	}

	repaired, err := m.Create(ctx, "run-1", "main")
	if err != nil {
		t.Fatalf("Create (repair): %v", err)
	}
	if repaired != baseCommit {
		t.Errorf("repaired commit = %s, want %s", repaired, baseCommit)
	}
	if _, err := os.Stat(runRoot); err != nil {
		t.Errorf("worktree directory not recreated: %v", err)
	}
}

// Issue 6: a Create interrupted after `worktree add` created the
// branch and checkout, but before anything else, must be retryable —
// the retry reuses the existing branch instead of failing on `-b`.

func TestCreate_RetryAfterInterruptedCreateReusesExistingBranch(t *testing.T) {
	repoDir, baseCommit := initTestRepo(t)
	m, err := New(repoDir, WithRoot(t.TempDir()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	runRoot := filepath.Join(m.worktreeDir, "run-1")

	// Simulate the state left behind by a Create that crashed right
	// after `worktree add` finished: the branch and checkout exist, but
	// this package never got to record anything.
	if _, err := runGit(ctx, repoDir, "worktree", "add", runRoot, "-b", "onrise/run-1", "main"); err != nil {
		t.Fatalf("simulate interrupted create: %v", err)
	}

	commit, err := m.Create(ctx, "run-1", "main")
	if err != nil {
		t.Fatalf("Create (retry after interrupted create): %v", err)
	}
	if commit != baseCommit {
		t.Errorf("commit = %s, want %s", commit, baseCommit)
	}
}

// Issue 4: Create re-validates the created paths after `worktree add`
// succeeds and rolls back if they are now unsafe. postAddExtraProtected
// is a test-only hook (see its doc comment) used here to exercise that
// path deterministically, since reproducing the genuine filesystem race
// it guards against is not practical in a unit test.

func TestCreate_PostAddRevalidationRollsBackOnNewlyUnsafeRoot(t *testing.T) {
	repoDir, _ := initTestRepo(t)
	root := t.TempDir()
	m, err := New(repoDir, WithRoot(root))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	postAddExtraProtected = func() []string { return []string{m.worktreeDir} }
	t.Cleanup(func() { postAddExtraProtected = nil })

	ctx := context.Background()
	if _, err := m.Create(ctx, "run-toctou", "main"); !errors.Is(err, ErrUnsafeRoot) {
		t.Fatalf("Create error = %v, want ErrUnsafeRoot", err)
	}

	runRoot := filepath.Join(m.worktreeDir, "run-toctou")
	if _, err := os.Stat(runRoot); !os.IsNotExist(err) {
		t.Errorf("worktree dir still exists after rollback: err=%v", err)
	}
	if _, err := os.Stat(metaPath(m.worktreeDir, "run-toctou")); !os.IsNotExist(err) {
		t.Errorf("base record still exists after rollback: err=%v", err)
	}
	list, err := runGit(ctx, repoDir, "worktree", "list", "--porcelain")
	if err != nil {
		t.Fatalf("worktree list: %v", err)
	}
	if strings.Contains(list, runRoot) {
		t.Errorf("worktree list still mentions rolled-back dir: %s", list)
	}
	if _, err := runGit(ctx, repoDir, "rev-parse", "--verify", "--quiet", "refs/heads/onrise/run-toctou"); err == nil {
		t.Error("branch onrise/run-toctou still exists after rollback")
	}
}

// --- Review round 3 fixes ---

// Issue 1: idempotent Create must compare the requested base against
// the RECORDED base, never against the worktree's current HEAD — HEAD
// legitimately moves once the agent commits inside its own worktree.

func TestCreate_IdempotentAfterAgentCommitSucceeds(t *testing.T) {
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
	if commit != baseCommit {
		t.Fatalf("commit = %s, want %s", commit, baseCommit)
	}

	runRoot := filepath.Join(m.worktreeDir, "run-1")
	if _, err := runGit(ctx, runRoot, "commit", "--allow-empty", "-m", "agent work"); err != nil {
		t.Fatalf("simulate agent commit: %v", err)
	}
	movedHead, err := runGit(ctx, runRoot, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse after agent commit: %v", err)
	}
	movedHead = strings.TrimSpace(movedHead)
	if movedHead == baseCommit {
		t.Fatalf("test setup broken: agent commit did not move HEAD")
	}

	replay, err := m.Create(ctx, "run-1", "main")
	if err != nil {
		t.Fatalf("Create (idempotent replay after agent commit): %v", err)
	}
	if replay != baseCommit {
		t.Errorf("replay commit = %s, want recorded base %s", replay, baseCommit)
	}

	headAfter, err := runGit(ctx, runRoot, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse after replay: %v", err)
	}
	if strings.TrimSpace(headAfter) != movedHead {
		t.Errorf("HEAD after replay = %s, want unchanged %s", strings.TrimSpace(headAfter), movedHead)
	}

	if _, err := runGit(ctx, repoDir, "checkout", "-b", "other"); err != nil {
		t.Fatalf("checkout other: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "extra.txt"), []byte("extra\n"), 0o600); err != nil {
		t.Fatalf("write extra: %v", err)
	}
	if _, err := runGit(ctx, repoDir, "add", "extra.txt"); err != nil {
		t.Fatalf("add extra: %v", err)
	}
	if _, err := runGit(ctx, repoDir, "commit", "-m", "extra"); err != nil {
		t.Fatalf("commit extra: %v", err)
	}
	if _, err := m.Create(ctx, "run-1", "other"); !errors.Is(err, ErrBaseMismatch) {
		t.Errorf("Create with a different base after agent commit: want errors.Is(err, ErrBaseMismatch), got %v", err)
	}
}

// Issue 2: the retry path must check an existing branch's tip before
// reusing it, and must fail without creating any worktree when the tip
// does not match the requested base.

func TestCreate_RetryWithMismatchedExistingBranchTipFails(t *testing.T) {
	repoDir, baseCommit := initTestRepo(t)
	m, err := New(repoDir, WithRoot(t.TempDir()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()

	if _, err := runGit(ctx, repoDir, "checkout", "-b", "other"); err != nil {
		t.Fatalf("checkout other: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "extra.txt"), []byte("extra\n"), 0o600); err != nil {
		t.Fatalf("write extra: %v", err)
	}
	if _, err := runGit(ctx, repoDir, "add", "extra.txt"); err != nil {
		t.Fatalf("add extra: %v", err)
	}
	if _, err := runGit(ctx, repoDir, "commit", "-m", "extra"); err != nil {
		t.Fatalf("commit extra: %v", err)
	}
	otherCommit, err := runGit(ctx, repoDir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse other: %v", err)
	}
	otherCommit = strings.TrimSpace(otherCommit)
	if otherCommit == baseCommit {
		t.Fatalf("test setup broken: otherCommit == baseCommit")
	}
	if _, err := runGit(ctx, repoDir, "branch", "onrise/run-1", "other"); err != nil {
		t.Fatalf("create pre-existing branch at the wrong tip: %v", err)
	}
	if _, err := runGit(ctx, repoDir, "checkout", "main"); err != nil {
		t.Fatalf("checkout main: %v", err)
	}

	if _, err := m.Create(ctx, "run-1", "main"); !errors.Is(err, ErrBaseMismatch) {
		t.Errorf("Create error = %v, want errors.Is(err, ErrBaseMismatch)", err)
	}

	runRoot := filepath.Join(m.worktreeDir, "run-1")
	if _, err := os.Stat(runRoot); !os.IsNotExist(err) {
		t.Errorf("worktree dir created despite mismatched branch tip: stat err = %v", err)
	}
	tip, err := runGit(ctx, repoDir, "rev-parse", "refs/heads/onrise/run-1")
	if err != nil {
		t.Fatalf("rev-parse branch: %v", err)
	}
	if strings.TrimSpace(tip) != otherCommit {
		t.Errorf("pre-existing branch tip = %s, want untouched %s", strings.TrimSpace(tip), otherCommit)
	}
}

// Issue 3: rollback must delete the branch only when this Create call
// created it, never one it merely reused.

func TestCreate_RollbackAfterReuseKeepsPreexistingBranch(t *testing.T) {
	repoDir, baseCommit := initTestRepo(t)
	root := t.TempDir()
	m, err := New(repoDir, WithRoot(root))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()
	runRoot := filepath.Join(m.worktreeDir, "run-1")

	if _, err := runGit(ctx, repoDir, "branch", "onrise/run-1", "main"); err != nil {
		t.Fatalf("create pre-existing branch at the correct base: %v", err)
	}

	postAddExtraProtected = func() []string { return []string{m.worktreeDir} }
	t.Cleanup(func() { postAddExtraProtected = nil })

	if _, err := m.Create(ctx, "run-1", "main"); !errors.Is(err, ErrUnsafeRoot) {
		t.Fatalf("Create error = %v, want ErrUnsafeRoot", err)
	}

	if _, err := os.Stat(runRoot); !os.IsNotExist(err) {
		t.Errorf("worktree dir still exists after rollback: err=%v", err)
	}
	tip, err := runGit(ctx, repoDir, "rev-parse", "--verify", "--quiet", "refs/heads/onrise/run-1")
	if err != nil {
		t.Fatal("branch onrise/run-1 was deleted by rollback despite being reused, not created, by this call")
	}
	if strings.TrimSpace(tip) != baseCommit {
		t.Errorf("branch tip = %s, want unchanged %s", strings.TrimSpace(tip), baseCommit)
	}
}

// --- Review round 4 fixes ---

// Issue: Create must not run a repository-wide `git worktree prune`
// when repairing its own stale, prunable entry — that would also drop
// other runs' unrelated stale entries.

func TestCreate_RetryAfterManualDeletionDoesNotPruneUnrelatedStaleEntry(t *testing.T) {
	repoDir, baseCommit := initTestRepo(t)
	m, err := New(repoDir, WithRoot(t.TempDir()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()

	if _, err := m.Create(ctx, "run-1", "main"); err != nil {
		t.Fatalf("Create run-1: %v", err)
	}
	if _, err := m.Create(ctx, "run-2", "main"); err != nil {
		t.Fatalf("Create run-2: %v", err)
	}

	run1Root := filepath.Join(m.worktreeDir, "run-1")
	run2Root := filepath.Join(m.worktreeDir, "run-2")

	// Simulate both run directories being deleted externally, leaving
	// their worktree administrative entries stale (prunable) without
	// this package's knowledge.
	if err := os.RemoveAll(run1Root); err != nil {
		t.Fatalf("remove run-1 dir: %v", err)
	}
	if err := os.RemoveAll(run2Root); err != nil {
		t.Fatalf("remove run-2 dir: %v", err)
	}

	commit, err := m.Create(ctx, "run-1", "main")
	if err != nil {
		t.Fatalf("Create (retry run-1 after manual deletion): %v", err)
	}
	if commit != baseCommit {
		t.Errorf("commit = %s, want %s", commit, baseCommit)
	}
	if _, err := os.Stat(run1Root); err != nil {
		t.Errorf("run-1 directory not recreated: %v", err)
	}

	// run-2's stale entry must survive untouched: still registered
	// (and its directory still gone), proving run-1's retry did not
	// run a repository-wide prune.
	listing, err := runGit(ctx, repoDir, "worktree", "list", "--porcelain")
	if err != nil {
		t.Fatalf("worktree list: %v", err)
	}
	if !strings.Contains(listing, run2Root) {
		t.Errorf("run-2's stale worktree entry was pruned away by run-1's retry:\n%s", listing)
	}
	if _, err := os.Stat(run2Root); !os.IsNotExist(err) {
		t.Errorf("run-2 directory unexpectedly recreated: err=%v", err)
	}
}

// Issue: rollbackCreate must not fall back to a repository-wide
// `git worktree prune` when `worktree remove` itself fails.

func TestCreate_RollbackOnAddFailureDoesNotPruneUnrelatedStaleEntry(t *testing.T) {
	repoDir, _ := initTestRepo(t)
	m, err := New(repoDir, WithRoot(t.TempDir()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()

	// An unrelated run with a stale (prunable) administrative entry
	// that must survive this test's rollback untouched.
	if _, err := m.Create(ctx, "run-unrelated", "main"); err != nil {
		t.Fatalf("Create run-unrelated: %v", err)
	}
	unrelatedRoot := filepath.Join(m.worktreeDir, "run-unrelated")
	if err := os.RemoveAll(unrelatedRoot); err != nil {
		t.Fatalf("remove run-unrelated dir: %v", err)
	}

	// Make `git worktree add` itself fail without ever registering
	// anything for run-1, by making its parent directory unwritable,
	// so rollback's `worktree remove --force` has nothing to remove and
	// fails.
	//nolint:gosec // worktreeDir is this test's own t.TempDir() path, not external input
	if err := os.Chmod(m.worktreeDir, 0o500); err != nil {
		t.Fatalf("chmod worktreeDir read-only: %v", err)
	}
	//nolint:gosec // worktreeDir is this test's own t.TempDir() path, not external input
	t.Cleanup(func() { _ = os.Chmod(m.worktreeDir, 0o700) })

	if _, err := m.Create(ctx, "run-1", "main"); err == nil {
		t.Fatal("Create with an unwritable worktree root: want error, got nil")
	}

	//nolint:gosec // worktreeDir is this test's own t.TempDir() path, not external input
	if err := os.Chmod(m.worktreeDir, 0o700); err != nil {
		t.Fatalf("restore worktreeDir permissions: %v", err)
	}

	listing, err := runGit(ctx, repoDir, "worktree", "list", "--porcelain")
	if err != nil {
		t.Fatalf("worktree list: %v", err)
	}
	if !strings.Contains(listing, unrelatedRoot) {
		t.Errorf("unrelated stale worktree entry was pruned away by rollback:\n%s", listing)
	}
}

// --- Review round 5 fixes ---

// Issue 1: a stale registration at this run's own path must be forced
// over only if it is genuinely this run's own branch — never a
// different branch or a detached checkout.

func TestCreate_RefusesForceOverDifferentBranchAtSamePath(t *testing.T) {
	repoDir, _ := initTestRepo(t)
	m, err := New(repoDir, WithRoot(t.TempDir()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()

	if _, err := runGit(ctx, repoDir, "branch", "other-branch", "main"); err != nil {
		t.Fatalf("create other-branch: %v", err)
	}
	runRoot := filepath.Join(m.worktreeDir, "run-1")
	if _, err := runGit(ctx, repoDir, "worktree", "add", runRoot, "other-branch"); err != nil {
		t.Fatalf("register run-1's path to a different branch: %v", err)
	}
	if err := os.RemoveAll(runRoot); err != nil {
		t.Fatalf("remove run-1 dir: %v", err)
	}

	if _, err := m.Create(ctx, "run-1", "main"); err == nil {
		t.Fatal("Create with its path registered to a different branch: want error, got nil")
	}

	listing, err := runGit(ctx, repoDir, "worktree", "list", "--porcelain")
	if err != nil {
		t.Fatalf("worktree list: %v", err)
	}
	if !strings.Contains(listing, "branch refs/heads/other-branch") {
		t.Errorf("other-branch's registration was removed:\n%s", listing)
	}
}

// Issue 2a: a root whose resolved path contains a newline or other
// control character must be rejected before any git command runs,
// since it would make this run's own path ambiguous in the
// line-oriented output of `git worktree list --porcelain`.

func TestCreate_RejectsRootPathContainingNewline(t *testing.T) {
	repoDir, _ := initTestRepo(t)
	base := t.TempDir()
	root := filepath.Join(base, "weird\nroot")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatalf("mkdir root containing a newline: %v", err)
	}
	m, err := New(repoDir, WithRoot(root))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()

	if _, err := m.Create(ctx, "run-1", "main"); !errors.Is(err, ErrUnsafeRoot) {
		t.Errorf("Create error = %v, want errors.Is(err, ErrUnsafeRoot)", err)
	}

	listing, err := runGit(ctx, repoDir, "worktree", "list", "--porcelain")
	if err != nil {
		t.Fatalf("worktree list: %v", err)
	}
	if strings.Contains(listing, "run-1") {
		t.Errorf("a worktree was registered despite the newline in root:\n%s", listing)
	}
}

// Issue 2a (delta): the control-character check must also catch a
// configured root whose own unresolved path contains a newline even
// when that path is a symlink to a line-safe target — resolving
// symlinks before checking, as the prior fix did exclusively, hides
// exactly that case, since the resolved form is clean.

func TestCreate_RejectsRootSymlinkNameContainingNewline(t *testing.T) {
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("look up real git: %v", err)
	}
	repoDir, _ := initTestRepo(t)

	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatalf("mkdir line-safe symlink target: %v", err)
	}
	linkName := filepath.Join(base, "weird\nlink")
	if err := os.Symlink(target, linkName); err != nil {
		t.Fatalf("symlink a newline-containing name to a line-safe target: %v", err)
	}

	logPath := filepath.Join(t.TempDir(), "git.log")
	fakeGitLoggingProxy(t, realGit, logPath)

	m, err := New(repoDir, WithRoot(linkName))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()

	if _, err := m.Create(ctx, "run-1", "main"); !errors.Is(err, ErrUnsafeRoot) {
		t.Fatalf("Create error = %v, want errors.Is(err, ErrUnsafeRoot)", err)
	}

	logged, err := os.ReadFile(logPath) //nolint:gosec // logPath is this test's own t.TempDir() path, not external input
	if err != nil {
		t.Fatalf("read git invocation log: %v", err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(logged)), "\n") {
		if line == "" {
			continue
		}
		if line != "--version" {
			t.Errorf("a git command other than the version probe ran before rejecting the unsafe root: %q", line)
		}
	}
}

// Issue 2b: parseWorktreeList must separate records correctly and
// capture detached/bare/locked/prunable, not just path and branch.

func TestParseWorktreeList_HandlesLockedPrunableDetachedBareRecords(t *testing.T) {
	listing := "worktree /repo\n" +
		"HEAD aaaa000000000000000000000000000000000a\n" +
		"bare\n" +
		"\n" +
		"worktree /repo/worktrees/run-1\n" +
		"HEAD bbbb000000000000000000000000000000000b\n" +
		"branch refs/heads/onrise/run-1\n" +
		"\n" +
		"worktree /repo/worktrees/run-2\n" +
		"HEAD cccc000000000000000000000000000000000c\n" +
		"detached\n" +
		"\n" +
		"worktree /repo/worktrees/run-3\n" +
		"HEAD dddd000000000000000000000000000000000d\n" +
		"branch refs/heads/onrise/run-3\n" +
		"locked some reason\n" +
		"\n" +
		"worktree /repo/worktrees/run-4\n" +
		"HEAD eeee000000000000000000000000000000000e\n" +
		"branch refs/heads/onrise/run-4\n" +
		"prunable gitdir file points to non-existent location\n" +
		"\n"

	entries := parseWorktreeList(listing)
	if len(entries) != 5 {
		t.Fatalf("len(entries) = %d, want 5: %+v", len(entries), entries)
	}

	byPath := make(map[string]worktreeEntry, len(entries))
	for _, e := range entries {
		byPath[e.path] = e
	}

	bareEntry := byPath["/repo"]
	if !bareEntry.bare || bareEntry.branch != "" {
		t.Errorf("bare entry = %+v, want bare=true, branch=\"\"", bareEntry)
	}

	run1 := byPath["/repo/worktrees/run-1"]
	if run1.branch != "refs/heads/onrise/run-1" || run1.detached || run1.locked || run1.prunable {
		t.Errorf("run-1 entry = %+v, want only branch set", run1)
	}

	run2 := byPath["/repo/worktrees/run-2"]
	if !run2.detached || run2.branch != "" {
		t.Errorf("run-2 entry = %+v, want detached=true, branch=\"\"", run2)
	}

	run3 := byPath["/repo/worktrees/run-3"]
	if run3.branch != "refs/heads/onrise/run-3" || !run3.locked {
		t.Errorf("run-3 entry = %+v, want branch set and locked=true", run3)
	}

	run4 := byPath["/repo/worktrees/run-4"]
	if run4.branch != "refs/heads/onrise/run-4" || !run4.prunable {
		t.Errorf("run-4 entry = %+v, want branch set and prunable=true", run4)
	}
}

// --- CI fix round 1 ---

// Issue: addWorktree compared `git worktree list --porcelain`'s
// entries (which git reports in canonical, symlink-resolved form)
// against the unresolved runRoot, so a configured root reached through
// a symlink — e.g. macOS's t.TempDir() under /var/folders, itself a
// symlink to /private/var/folders — made this run's own registration
// look like a different path. This is reproducible on Linux too, via
// an explicit symlinked root, without needing macOS's particular
// temp-dir layout.

func TestCreate_RetryAfterManualDeletionThroughSymlinkedRootSucceeds(t *testing.T) {
	repoDir, baseCommit := initTestRepo(t)
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatalf("mkdir real root: %v", err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatalf("symlink root: %v", err)
	}

	m, err := New(repoDir, WithRoot(link))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()

	if _, err := m.Create(ctx, "run-1", "main"); err != nil {
		t.Fatalf("Create: %v", err)
	}
	runRoot := filepath.Join(m.worktreeDir, "run-1")
	if err := os.RemoveAll(runRoot); err != nil {
		t.Fatalf("remove run-1 dir: %v", err)
	}

	commit, err := m.Create(ctx, "run-1", "main")
	if err != nil {
		t.Fatalf("Create (retry through symlinked root): %v", err)
	}
	if commit != baseCommit {
		t.Errorf("commit = %s, want %s", commit, baseCommit)
	}
	if _, err := os.Stat(runRoot); err != nil {
		t.Errorf("run-1 directory not recreated: %v", err)
	}
}

func TestCreate_RefusesForceOverDifferentBranchAtSamePathThroughSymlinkedRoot(t *testing.T) {
	repoDir, _ := initTestRepo(t)
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatalf("mkdir real root: %v", err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatalf("symlink root: %v", err)
	}

	m, err := New(repoDir, WithRoot(link))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx := context.Background()

	if _, err := runGit(ctx, repoDir, "branch", "other-branch", "main"); err != nil {
		t.Fatalf("create other-branch: %v", err)
	}
	runRoot := filepath.Join(m.worktreeDir, "run-1")
	if _, err := runGit(ctx, repoDir, "worktree", "add", runRoot, "other-branch"); err != nil {
		t.Fatalf("register run-1's path to a different branch: %v", err)
	}
	if err := os.RemoveAll(runRoot); err != nil {
		t.Fatalf("remove run-1 dir: %v", err)
	}

	if _, err := m.Create(ctx, "run-1", "main"); err == nil {
		t.Fatal("Create with its path registered to a different branch, through a symlinked root: want error, got nil")
	}

	listing, err := runGit(ctx, repoDir, "worktree", "list", "--porcelain")
	if err != nil {
		t.Fatalf("worktree list: %v", err)
	}
	if !strings.Contains(listing, "branch refs/heads/other-branch") {
		t.Errorf("other-branch's registration was removed:\n%s", listing)
	}
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
