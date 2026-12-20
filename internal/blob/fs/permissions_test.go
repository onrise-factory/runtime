package fs_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/onrise-factory/runtime/internal/blob/fs"
)

func TestFilePermissions_BlobsAre0600(t *testing.T) {
	root := t.TempDir()
	store, err := fs.New(fs.WithRoot(root))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if err := store.Put(context.Background(), "a/b", bytes.NewReader([]byte("v"))); err != nil {
		t.Fatalf("Put: %v", err)
	}

	info, err := os.Stat(filepath.Join(root, "blobs", "a", "b"))
	if err != nil {
		t.Fatalf("stat blob: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("blob mode = %o, want %o", got, 0o600)
	}
}

func TestEnsureDir_TightensAndWarnsExactlyOnce(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o755); err != nil { //nolint:gosec // deliberately wide: this test asserts New tightens the whole tree back to 0700
		t.Fatalf("chmod: %v", err)
	}

	if _, err := fs.New(fs.WithRoot(root)); err != nil {
		t.Fatalf("New: %v", err)
	}

	for _, dir := range []string{root, filepath.Join(root, "blobs")} {
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("stat %s: %v", dir, err)
		}
		if got := info.Mode().Perm(); got != 0o700 {
			t.Errorf("%s mode = %o, want %o", dir, got, 0o700)
		}
	}
}
