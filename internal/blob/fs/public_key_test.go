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

// TestPutGetExists_RejectInvalidKeysBeforeTouchingFilesystem proves AC9
// through the public API — not just validateKey directly (key_test.go) —
// for each of Put, Get and Exists, and confirms the rejection happens
// before any filesystem access: the blobs directory stays empty.
func TestPutGetExists_RejectInvalidKeysBeforeTouchingFilesystem(t *testing.T) {
	invalidKeys := []string{"", "/abs", "../escape", "a/../b", "a/.."}

	for _, key := range invalidKeys {
		t.Run("key="+key, func(t *testing.T) {
			root := t.TempDir()
			store, err := fs.New(fs.WithRoot(root))
			if err != nil {
				t.Fatalf("New: %v", err)
			}

			if err := store.Put(context.Background(), key, bytes.NewReader([]byte("x"))); err == nil || !errors.Is(err, fs.ErrInvalidKey) {
				t.Errorf("Put(%q) = %v, want errors.Is(err, fs.ErrInvalidKey)", key, err)
			}

			if _, err := store.Get(context.Background(), key); err == nil || !errors.Is(err, fs.ErrInvalidKey) {
				t.Errorf("Get(%q) = %v, want errors.Is(err, fs.ErrInvalidKey)", key, err)
			}

			if exists, err := store.Exists(context.Background(), key); err == nil || !errors.Is(err, fs.ErrInvalidKey) {
				t.Errorf("Exists(%q) = (%v, %v), want (_, errors.Is(err, fs.ErrInvalidKey))", key, exists, err)
			}

			entries, err := os.ReadDir(filepath.Join(root, "blobs"))
			if err != nil {
				t.Fatalf("ReadDir blobs: %v", err)
			}
			if len(entries) != 0 {
				t.Errorf("blobs directory has %d entries after rejected calls, want 0 (key rejection must happen before any filesystem access)", len(entries))
			}
		})
	}
}
