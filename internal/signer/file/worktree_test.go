package file_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/onrise-factory/runtime/internal/signer/file"
)

// linkKeysInto creates home/<forbidden>/run-1 and a symlink home/keys
// pointing at it, so the configured key path
// (home/keys/ed25519) resolves inside home/<forbidden>/run-1.
func linkKeysInto(t *testing.T, home, forbidden string) {
	t.Helper()

	target := filepath.Join(home, forbidden, "run-1")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", target, err)
	}
	if err := os.Symlink(target, filepath.Join(home, "keys")); err != nil {
		t.Fatalf("symlink keys -> %s: %v", target, err)
	}
}

func assertNothingCreatedUnder(t *testing.T, dir string) {
	t.Helper()

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	if len(entries) != 0 {
		t.Errorf("dir %s has %d entries, want 0 (nothing should have been created)", dir, len(entries))
	}
}

func TestFileSigner_RefusesPathInsideWorktree(t *testing.T) {
	for _, forbidden := range []string{"worktrees", "holdout-worktrees"} {
		t.Run(forbidden, func(t *testing.T) {
			home := t.TempDir()
			linkKeysInto(t, home, forbidden)

			_, err := file.New(file.WithHome(home))
			if err == nil {
				t.Fatalf("New: want error for a key path inside %s, got nil", forbidden)
			}

			var forbiddenErr *file.ForbiddenPathError
			if !errors.As(err, &forbiddenErr) {
				t.Fatalf("error = %v, want *file.ForbiddenPathError", err)
			}
			assertExactForbiddenPathMessage(t, err, forbiddenErr)

			assertNothingCreatedUnder(t, filepath.Join(home, forbidden, "run-1"))
		})
	}
}

// assertExactForbiddenPathMessage checks err's message against
// spec.md's exact wording for AC8, using forbiddenErr.Path (the
// resolved path New itself reported) as <path>.
func assertExactForbiddenPathMessage(t *testing.T, err error, forbiddenErr *file.ForbiddenPathError) {
	t.Helper()

	want := "signer: key path " + forbiddenErr.Path + " resolves inside a worktree or scenarios directory, refusing to use it"
	if err.Error() != want {
		t.Errorf("error = %q, want %q", err.Error(), want)
	}
}

func TestFileSigner_RefusesPathInsideScenarios(t *testing.T) {
	home := t.TempDir()
	linkKeysInto(t, home, "scenarios")

	_, err := file.New(file.WithHome(home))
	if err == nil {
		t.Fatal("New: want error for a key path inside scenarios, got nil")
	}

	var forbiddenErr *file.ForbiddenPathError
	if !errors.As(err, &forbiddenErr) {
		t.Fatalf("error = %v, want *file.ForbiddenPathError", err)
	}
	assertExactForbiddenPathMessage(t, err, forbiddenErr)

	assertNothingCreatedUnder(t, filepath.Join(home, "scenarios", "run-1"))
}

func TestFileSigner_AcceptsSiblingOfForbiddenDir(t *testing.T) {
	home := t.TempDir()
	target := filepath.Join(home, "worktrees-other")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", target, err)
	}
	if err := os.Symlink(target, filepath.Join(home, "keys")); err != nil {
		t.Fatalf("symlink keys -> %s: %v", target, err)
	}

	if _, err := file.New(file.WithHome(home)); err != nil {
		t.Fatalf("New: want success for a key path under a sibling of worktrees/, got error: %v", err)
	}

	if _, err := os.Stat(filepath.Join(target, "ed25519")); err != nil {
		t.Errorf("stat key file under sibling dir: %v", err)
	}
}
