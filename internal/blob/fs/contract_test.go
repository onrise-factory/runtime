package fs_test

import (
	"testing"

	"github.com/onrise-factory/runtime/internal/blob/contracttest"
	"github.com/onrise-factory/runtime/internal/blob/fs"
	"github.com/onrise-factory/runtime/internal/core"
)

func TestFSStore_ContractSuite(t *testing.T) {
	contracttest.RunBlobStore(t, func(t *testing.T) core.BlobStore {
		t.Helper()
		store, err := fs.New(fs.WithRoot(t.TempDir()))
		if err != nil {
			t.Fatalf("New: %v", err)
		}
		return store
	})
}
