package sqlite_test

import (
	"context"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

// TestWithTx_NestedCallReturnsBoundedErrorWithoutHanging proves that
// calling WithTx again, with the same ctx, from inside an in-progress
// WithTx's fn fails within the DSN's busy_timeout instead of hanging
// forever — ctx here deliberately carries no deadline, so a true hang
// would never resolve on its own. The outer call still commits once the
// nested call gives up.
func TestWithTx_NestedCallReturnsBoundedErrorWithoutHanging(t *testing.T) {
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

	// Deliberately no deadline: proves the bound comes from the DSN's
	// busy_timeout, not from ctx.
	ctx := context.Background()
	var nestedErr error
	var nestedFnRan bool

	start := time.Now()
	done := make(chan error, 1)
	go func() {
		done <- store.WithTx(ctx, func(tx core.StoreTx) error {
			nestedErr = store.WithTx(ctx, func(core.StoreTx) error {
				nestedFnRan = true
				return nil
			})
			return tx.CreateRun(ctx, run)
		})
	}()

	// The busy_timeout is 5000ms (see dsn); allow generous slack above
	// that before concluding the nested call actually hung.
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("outer WithTx: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("WithTx with a nested call hung well past the busy_timeout instead of returning a bounded error")
	}
	elapsed := time.Since(start)

	if nestedFnRan {
		t.Error("nested WithTx's fn ran; it must fail to begin its transaction before starting one")
	}
	if nestedErr == nil {
		t.Fatal("nested WithTx = nil, want a bounded error (the outer call still holds the write lock)")
	}
	if elapsed < 4*time.Second {
		t.Errorf("nested WithTx returned after only %s, want roughly the 5000ms busy_timeout (proves it waited for the lock, not that it failed immediately)", elapsed)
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
