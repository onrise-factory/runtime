package sqlite_test

import (
	"context"
	"testing"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/store/contracttest"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

func TestSQLiteStore_ContractSuite(t *testing.T) {
	contracttest.RunStore(t, func(t *testing.T) core.Store {
		t.Helper()
		store, err := sqlite.Open(context.Background(), sqlite.WithRoot(t.TempDir()))
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		t.Cleanup(func() { _ = store.Close() })
		return store
	})
}
