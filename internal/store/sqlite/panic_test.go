package sqlite_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

// TestWithTx_PanicRollsBackAndReleasesConnection proves that a panic
// inside WithTx's fn is rolled back, not left open: a following WithTx
// call must succeed promptly rather than hang waiting for the (single,
// per Store.SetMaxOpenConns(1)) connection a leaked transaction would
// still be holding.
func TestWithTx_PanicRollsBackAndReleasesConnection(t *testing.T) {
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(t.TempDir()))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	run := core.Run{
		ID:        "run-panic",
		Factory:   "example-factory",
		State:     core.RunQueued,
		CreatedAt: time.Now().UTC().Truncate(time.Second),
		Version:   1,
	}

	func() {
		defer func() { _ = recover() }()
		_ = store.WithTx(context.Background(), func(tx core.StoreTx) error {
			if err := tx.CreateRun(context.Background(), run); err != nil {
				t.Fatalf("CreateRun inside panicking WithTx: %v", err)
			}
			panic("panic_test: deliberate panic inside WithTx")
		})
		t.Fatal("WithTx returned normally after fn panicked, want the panic to propagate")
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	err = store.WithTx(ctx, func(tx core.StoreTx) error {
		_, err := tx.GetRun(ctx, run.ID)
		return err
	})
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WithTx after panic hung until the timeout instead of releasing the connection: %v", err)
	}
	if !errors.Is(err, core.ErrNotFound) {
		t.Fatalf("GetRun after panicking WithTx = %v, want errors.Is(err, core.ErrNotFound) (the panicked write must have rolled back)", err)
	}
}
