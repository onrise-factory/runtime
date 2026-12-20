package fs_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/onrise-factory/runtime/internal/blob/fs"
)

// TestNew_RejectsSymlinkedBlobsDirectory proves that a pre-existing
// "<root>/blobs" that is itself a symlink to somewhere outside root
// cannot be used to escape root: New must fail (rather than quietly
// confining every later Put/Get/Exists to whatever the symlink points
// at), and nothing may be written under the symlink's target. New
// resolves "blobs" through the *os.Root it opens on root, the same way
// it resolves an ordinary key, rather than by path, so this is the
// os.Root-level refusal itself, not just ensureBlobsDir's Lstat.
func TestNew_RejectsSymlinkedBlobsDirectory(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Mkdir(filepath.Join(outside, "blobs"), 0o700); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if err := os.Symlink(filepath.Join(outside, "blobs"), filepath.Join(root, "blobs")); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	store, err := fs.New(fs.WithRoot(root))
	if err == nil {
		t.Fatalf("New succeeded with a symlinked blobs directory; store = %v", store)
	}

	entries, readErr := os.ReadDir(filepath.Join(outside, "blobs"))
	if readErr != nil {
		t.Fatalf("ReadDir %s: %v", filepath.Join(outside, "blobs"), readErr)
	}
	if len(entries) != 0 {
		t.Errorf("outside blobs directory has %d entries, want 0 (nothing should ever have been written there)", len(entries))
	}
}
