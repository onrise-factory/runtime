package worktree

import (
	"os"
	"path/filepath"
	"testing"
)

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
