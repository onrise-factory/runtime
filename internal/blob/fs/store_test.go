package fs_test

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/onrise-factory/runtime/internal/blob/fs"
)

func TestStore_PutGetExists_Basic(t *testing.T) {
	store, err := fs.New(fs.WithRoot(t.TempDir()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	exists, err := store.Exists(context.Background(), "a/b")
	if err != nil {
		t.Fatalf("Exists (before Put): %v", err)
	}
	if exists {
		t.Error("Exists (before Put) = true, want false")
	}

	want := []byte("hello blob")
	if err := store.Put(context.Background(), "a/b", bytes.NewReader(want)); err != nil {
		t.Fatalf("Put: %v", err)
	}

	exists, err = store.Exists(context.Background(), "a/b")
	if err != nil {
		t.Fatalf("Exists (after Put): %v", err)
	}
	if !exists {
		t.Error("Exists (after Put) = false, want true")
	}

	r, err := store.Get(context.Background(), "a/b")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer func() { _ = r.Close() }()

	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("Get = %q, want %q", got, want)
	}
}
