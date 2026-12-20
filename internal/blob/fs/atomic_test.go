package fs_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"github.com/onrise-factory/runtime/internal/blob/fs"
	"github.com/onrise-factory/runtime/internal/core"
)

func TestPut_RenameHookFailureLeavesPriorContentIntact(t *testing.T) {
	t.Run("prior blob exists", func(t *testing.T) {
		hookErr := errors.New("atomic_test: simulated crash before rename")
		var failNext bool

		store, err := fs.New(fs.WithRoot(t.TempDir()), fs.WithRenameHook(func() error {
			if failNext {
				return hookErr
			}
			return nil
		}))
		if err != nil {
			t.Fatalf("New: %v", err)
		}

		original := []byte("original content")
		if err := store.Put(context.Background(), "key", bytes.NewReader(original)); err != nil {
			t.Fatalf("Put (original): %v", err)
		}

		failNext = true
		err = store.Put(context.Background(), "key", bytes.NewReader([]byte("new content")))
		if !errors.Is(err, hookErr) {
			t.Fatalf("Put (failing) = %v, want errors.Is(err, hookErr)", err)
		}

		r, err := store.Get(context.Background(), "key")
		if err != nil {
			t.Fatalf("Get after failed Put: %v", err)
		}
		defer func() { _ = r.Close() }()
		got, err := io.ReadAll(r)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if !bytes.Equal(got, original) {
			t.Errorf("Get after failed Put = %q, want original %q (not truncated, not new)", got, original)
		}

		exists, err := store.Exists(context.Background(), "key")
		if err != nil {
			t.Fatalf("Exists after failed Put: %v", err)
		}
		if !exists {
			t.Error("Exists after failed Put = false, want true (the complete prior blob is still there)")
		}
	})

	t.Run("no prior blob", func(t *testing.T) {
		hookErr := errors.New("atomic_test: simulated crash before rename")
		store, err := fs.New(fs.WithRoot(t.TempDir()), fs.WithRenameHook(func() error { return hookErr }))
		if err != nil {
			t.Fatalf("New: %v", err)
		}

		err = store.Put(context.Background(), "key", bytes.NewReader([]byte("new content")))
		if !errors.Is(err, hookErr) {
			t.Fatalf("Put = %v, want errors.Is(err, hookErr)", err)
		}

		_, err = store.Get(context.Background(), "key")
		if !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("Get after failed Put = %v, want errors.Is(err, core.ErrNotFound)", err)
		}

		exists, err := store.Exists(context.Background(), "key")
		if err != nil {
			t.Fatalf("Exists after failed Put: %v", err)
		}
		if exists {
			t.Error("Exists after failed Put = true, want false (there was no prior blob)")
		}
	})
}
