// Package contracttest exports a portable test suite any core.BlobStore
// implementation can run against itself.
package contracttest

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"github.com/onrise-factory/runtime/internal/core"
)

// BlobStoreFactory returns a fresh, empty core.BlobStore for one subtest,
// registering its own teardown via t.Cleanup.
type BlobStoreFactory func(t *testing.T) core.BlobStore

// RunBlobStore runs the BlobStore contract as subtests of t, using
// t.Run, against stores newStore constructs.
func RunBlobStore(t *testing.T, newStore BlobStoreFactory) {
	t.Helper()

	t.Run("Put_Get_RoundTrip", func(t *testing.T) {
		store := newStore(t)
		want := []byte("contract test blob content")

		if err := store.Put(context.Background(), "key-round-trip", bytes.NewReader(want)); err != nil {
			t.Fatalf("Put: %v", err)
		}

		r, err := store.Get(context.Background(), "key-round-trip")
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
	})

	t.Run("Exists_FalseBeforePut_TrueAfter", func(t *testing.T) {
		store := newStore(t)

		exists, err := store.Exists(context.Background(), "key-exists")
		if err != nil {
			t.Fatalf("Exists (before Put): %v", err)
		}
		if exists {
			t.Error("Exists (before Put) = true, want false")
		}

		if err := store.Put(context.Background(), "key-exists", bytes.NewReader([]byte("x"))); err != nil {
			t.Fatalf("Put: %v", err)
		}

		exists, err = store.Exists(context.Background(), "key-exists")
		if err != nil {
			t.Fatalf("Exists (after Put): %v", err)
		}
		if !exists {
			t.Error("Exists (after Put) = false, want true")
		}
	})

	t.Run("Get_And_Exists_OnUnknownKey", func(t *testing.T) {
		store := newStore(t)

		_, err := store.Get(context.Background(), "never-put")
		if err == nil || !errors.Is(err, core.ErrNotFound) {
			t.Errorf("Get (unknown key) = %v, want errors.Is(err, core.ErrNotFound)", err)
		}

		exists, err := store.Exists(context.Background(), "never-put")
		if err != nil {
			t.Errorf("Exists (unknown key) error = %v, want nil", err)
		}
		if exists {
			t.Error("Exists (unknown key) = true, want false")
		}
	})

	t.Run("Put_Twice_SameKeySameBytes_IsIdempotent", func(t *testing.T) {
		store := newStore(t)
		want := []byte("repeated content")

		for i := 0; i < 2; i++ {
			if err := store.Put(context.Background(), "key-idempotent", bytes.NewReader(want)); err != nil {
				t.Fatalf("Put (call %d): %v", i+1, err)
			}
		}

		r, err := store.Get(context.Background(), "key-idempotent")
		if err != nil {
			t.Fatalf("Get: %v", err)
		}
		defer func() { _ = r.Close() }()

		got, err := io.ReadAll(r)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("Get after repeat Put = %q, want %q", got, want)
		}
	})
}
