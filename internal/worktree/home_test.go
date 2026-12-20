package worktree

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveRoot_DefaultsAndOverride(t *testing.T) {
	t.Run("explicit override wins", func(t *testing.T) {
		got, err := resolveRoot("/explicit/dir")
		if err != nil {
			t.Fatalf("resolveRoot: %v", err)
		}
		if got != "/explicit/dir" {
			t.Errorf("resolveRoot = %q, want %q", got, "/explicit/dir")
		}
	})

	t.Run("ONRISE_HOME env var", func(t *testing.T) {
		t.Setenv("ONRISE_HOME", "/env/dir")
		got, err := resolveRoot("")
		if err != nil {
			t.Fatalf("resolveRoot: %v", err)
		}
		if got != "/env/dir" {
			t.Errorf("resolveRoot = %q, want %q", got, "/env/dir")
		}
	})

	t.Run("falls back to ~/.onrise", func(t *testing.T) {
		t.Setenv("ONRISE_HOME", "")
		home := t.TempDir()
		t.Setenv("HOME", home)
		got, err := resolveRoot("")
		if err != nil {
			t.Fatalf("resolveRoot: %v", err)
		}
		want := filepath.Join(home, ".onrise")
		if got != want {
			t.Errorf("resolveRoot = %q, want %q", got, want)
		}
		if _, err := os.Stat(home); err != nil {
			t.Fatalf("stat %s: %v", home, err)
		}
	})
}
