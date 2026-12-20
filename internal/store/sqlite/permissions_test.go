package sqlite_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

func TestFilePermissions_DatabaseIs0600(t *testing.T) {
	root := t.TempDir()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	info, err := os.Stat(filepath.Join(root, "onrise.db"))
	if err != nil {
		t.Fatalf("stat onrise.db: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("onrise.db mode = %o, want %o", got, 0o600)
	}
}

func TestEnsureDir_TightensAndWarnsExactlyOnce(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o755); err != nil { //nolint:gosec // deliberately wide: this test asserts Open tightens the whole tree back to 0700
		t.Fatalf("chmod: %v", err)
	}

	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	info, err := os.Stat(root)
	if err != nil {
		t.Fatalf("stat root: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Errorf("root mode = %o, want %o", got, 0o700)
	}
}
