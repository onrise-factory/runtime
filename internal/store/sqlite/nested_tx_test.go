package sqlite_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

// TestWithTx_NestedCallReturnsErrNestedTxWithoutBlocking proves that
// calling WithTx again, with the same ctx, from inside an in-progress
// WithTx's fn returns sqlite.ErrNestedTx promptly instead of blocking
// forever waiting for the Store's single connection (which the outer
// call already holds) — ctx here deliberately carries no deadline, so a
// hang would never resolve on its own.
func TestWithTx_NestedCallReturnsErrNestedTxWithoutBlocking(t *testing.T) {
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(t.TempDir()))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	run := core.Run{
		ID:        "run-nested",
		Factory:   "example-factory",
		State:     core.RunQueued,
		CreatedAt: time.Now().UTC().Truncate(time.Second),
		Version:   1,
	}

	// Deliberately no deadline: proves the fix avoids a real hang, not
	// just a timeout-bounded one.
	ctx := context.Background()
	var nestedErr error

	done := make(chan error, 1)
	go func() {
		done <- store.WithTx(ctx, func(tx core.StoreTx) error {
			nestedErr = store.WithTx(ctx, func(core.StoreTx) error {
				t.Error("nested WithTx's fn ran; it must be rejected before starting a transaction")
				return nil
			})
			return tx.CreateRun(ctx, run)
		})
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("outer WithTx: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("WithTx with a nested call hung instead of returning sqlite.ErrNestedTx promptly")
	}

	if !errors.Is(nestedErr, sqlite.ErrNestedTx) {
		t.Fatalf("nested WithTx = %v, want errors.Is(err, sqlite.ErrNestedTx)", nestedErr)
	}

	var got core.Run
	err = store.WithTx(context.Background(), func(tx core.StoreTx) error {
		var err error
		got, err = tx.GetRun(context.Background(), run.ID)
		return err
	})
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	if got.ID != run.ID {
		t.Errorf("outer transaction did not commit: GetRun = %+v", got)
	}
}
