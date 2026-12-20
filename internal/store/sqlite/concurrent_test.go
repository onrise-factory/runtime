package sqlite_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

// TestWithTx_TwoConcurrentCallersSharingCtxBothSucceed proves that two
// unrelated, concurrent WithTx calls that happen to share one ctx value
// (context.Background(), as real callers commonly do) both succeed, one
// after the other, instead of one of them being mistaken for a nested
// call on the other.
func TestWithTx_TwoConcurrentCallersSharingCtxBothSucceed(t *testing.T) {
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(t.TempDir()))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	ctx := context.Background()
	ids := []string{"run-concurrent-a", "run-concurrent-b"}

	var wg sync.WaitGroup
	errs := make([]error, len(ids))
	wg.Add(len(ids))
	for i, id := range ids {
		go func(i int, id string) {
			defer wg.Done()
			errs[i] = store.WithTx(ctx, func(tx core.StoreTx) error {
				return tx.CreateRun(ctx, core.Run{
					ID:        id,
					Factory:   "example-factory",
					State:     core.RunQueued,
					CreatedAt: time.Now().UTC().Truncate(time.Second),
					Version:   1,
				})
			})
		}(i, id)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("WithTx (%s): %v", ids[i], err)
		}
	}

	for _, id := range ids {
		err := store.WithTx(ctx, func(tx core.StoreTx) error {
			_, err := tx.GetRun(ctx, id)
			return err
		})
		if err != nil {
			t.Errorf("GetRun(%s) after concurrent CreateRun: %v", id, err)
		}
	}
}
