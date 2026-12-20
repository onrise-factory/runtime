package fs_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/onrise-factory/runtime/internal/blob/fs"
)

// TestStore_RejectsSymlinkedParentDirectory proves a symlink planted at a
// parent-directory path component cannot redirect Put, Get or Exists
// outside the blob root.
func TestStore_RejectsSymlinkedParentDirectory(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()

	store, err := fs.New(fs.WithRoot(root))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	blobsDir := filepath.Join(root, "blobs")
	if err := os.Symlink(outside, filepath.Join(blobsDir, "evil")); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	t.Run("Put", func(t *testing.T) {
		err := store.Put(context.Background(), "evil/file.txt", bytes.NewReader([]byte("payload")))
		if err == nil || !errors.Is(err, fs.ErrInvalidKey) {
			t.Fatalf("Put = %v, want errors.Is(err, fs.ErrInvalidKey)", err)
		}
		if _, statErr := os.Stat(filepath.Join(outside, "file.txt")); statErr == nil {
			t.Error("Put wrote through the symlinked parent directory into outside")
		}
	})

	t.Run("Get", func(t *testing.T) {
		_, err := store.Get(context.Background(), "evil/file.txt")
		if err == nil || !errors.Is(err, fs.ErrInvalidKey) {
			t.Fatalf("Get = %v, want errors.Is(err, fs.ErrInvalidKey)", err)
		}
	})

	t.Run("Exists", func(t *testing.T) {
		exists, err := store.Exists(context.Background(), "evil/file.txt")
		if err == nil || !errors.Is(err, fs.ErrInvalidKey) {
			t.Fatalf("Exists = (%v, %v), want (_, errors.Is(err, fs.ErrInvalidKey))", exists, err)
		}
	})
}

// TestStore_RejectsSymlinkedFinalPath proves a symlink planted at the
// final path component cannot be read through, written through, or
// reported as present by Get, Put or Exists.
func TestStore_RejectsSymlinkedFinalPath(t *testing.T) {
	root := t.TempDir()
	secretDir := t.TempDir()
	secretPath := filepath.Join(secretDir, "secret.txt")
	secretContent := []byte("outside secret content")
	if err := os.WriteFile(secretPath, secretContent, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	store, err := fs.New(fs.WithRoot(root))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	blobsDir := filepath.Join(root, "blobs")
	if err := os.Symlink(secretPath, filepath.Join(blobsDir, "linked")); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	t.Run("Get", func(t *testing.T) {
		r, err := store.Get(context.Background(), "linked")
		if err == nil || !errors.Is(err, fs.ErrInvalidKey) {
			if err == nil {
				_ = r.Close()
			}
			t.Fatalf("Get = %v, want errors.Is(err, fs.ErrInvalidKey)", err)
		}
	})

	t.Run("Exists", func(t *testing.T) {
		exists, err := store.Exists(context.Background(), "linked")
		if err == nil || !errors.Is(err, fs.ErrInvalidKey) {
			t.Fatalf("Exists = (%v, %v), want (_, errors.Is(err, fs.ErrInvalidKey))", exists, err)
		}
	})

	t.Run("Put", func(t *testing.T) {
		err := store.Put(context.Background(), "linked", bytes.NewReader([]byte("overwrite attempt")))
		if err == nil || !errors.Is(err, fs.ErrInvalidKey) {
			t.Fatalf("Put = %v, want errors.Is(err, fs.ErrInvalidKey)", err)
		}

		got, readErr := os.ReadFile(secretPath) //nolint:gosec // secretPath is this test's own fixed path, not external input
		if readErr != nil {
			t.Fatalf("ReadFile secret: %v", readErr)
		}
		if !bytes.Equal(got, secretContent) {
			t.Errorf("secret file content changed: got %q, want %q", got, secretContent)
		}
	})
}
