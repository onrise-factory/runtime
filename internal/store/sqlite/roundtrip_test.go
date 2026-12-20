package sqlite_test

import (
	"context"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

func TestStore_CreateRunThenGetRun_RoundTrips(t *testing.T) {
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(t.TempDir()))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	want := core.Run{
		ID:        "run-1",
		Factory:   "example-factory",
		State:     core.RunQueued,
		CreatedAt: time.Now().UTC().Truncate(time.Second),
		Version:   1,
	}

	err = store.WithTx(context.Background(), func(tx core.StoreTx) error {
		return tx.CreateRun(context.Background(), want)
	})
	if err != nil {
		t.Fatalf("CreateRun: %v", err)
	}

	var got core.Run
	err = store.WithTx(context.Background(), func(tx core.StoreTx) error {
		var err error
		got, err = tx.GetRun(context.Background(), want.ID)
		return err
	})
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}

	if got != want {
		t.Errorf("GetRun = %+v, want %+v", got, want)
	}
}
