package scenario

import (
	"os"
	"path/filepath"
	"testing"
)

func TestValidateComponent_RejectsBadNames(t *testing.T) {
	bad := []string{"", ".", "..", "a/b", "a\\b", "a\x01b"}
	for _, name := range bad {
		if err := validateComponent(name); err == nil {
			t.Errorf("validateComponent(%q) = nil, want error", name)
		}
	}
	if err := validateComponent("ok-name_1"); err != nil {
		t.Errorf("validateComponent(%q) = %v, want nil", "ok-name_1", err)
	}
}

func TestNew_CreatesTopLevelDirectories(t *testing.T) {
	root := t.TempDir()

	if _, err := New("/does/not/matter/yet", WithRoot(root)); err != nil {
		t.Fatalf("New: %v", err)
	}

	for _, name := range []string{"holdout-worktrees", "runs"} {
		info, err := os.Stat(filepath.Join(root, name))
		if err != nil {
			t.Fatalf("stat %s: %v", name, err)
		}
		if !info.IsDir() {
			t.Fatalf("%s is not a directory", name)
		}
		if got := info.Mode().Perm(); got != 0o700 {
			t.Errorf("%s mode = %o, want %o", name, got, 0o700)
		}
	}
}

func TestNew_TightensWiderTopLevelDirectories(t *testing.T) {
	root := t.TempDir()
	wide := filepath.Join(root, "holdout-worktrees")
	if err := os.MkdirAll(wide, 0o755); err != nil { //nolint:gosec // deliberately wide: this test asserts New tightens it back to 0700
		t.Fatalf("MkdirAll: %v", err)
	}

	if _, err := New("/does/not/matter/yet", WithRoot(root)); err != nil {
		t.Fatalf("New: %v", err)
	}

	info, err := os.Stat(wide)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Errorf("mode = %o, want %o", got, 0o700)
	}
}
