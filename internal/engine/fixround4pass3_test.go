package engine_test

import (
	"context"
	"os"
	"testing"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
	"github.com/onrise-factory/runtime/spike/harness"
)

// TestShimStart_NoBaseCommitRecord_WhenAdapterNeverPersistsIntent is a
// cross-review regression test (cross-review pass 3, issue 1): the
// harness shim's base-commit record (commits.json) must come from what
// the adapter actually persisted, read back after the fact, never from
// the shim's own git-init return value recorded unconditionally up
// front. Proof: force shimEngine.Start to fail before eng.Start ever
// gets to record intent (by pre-creating the run row shimCreateRun
// would otherwise create), and assert no base-commit record exists
// afterward. Against the pre-fix code, which called
// harness.RecordCommits unconditionally before ever touching the
// adapter, this record would already exist.
func TestShimStart_NoBaseCommitRecord_WhenAdapterNeverPersistsIntent(t *testing.T) {
	ctx := context.Background()
	env := &harness.Env{
		Home:        t.TempDir(),
		WorktreeDir: t.TempDir(),
		Announce:    func(harness.KillPoint) error { return nil },
		Status:      func(string) error { return nil },
	}
	run := harness.RunSpec{RunID: "run-pass3", AttemptID: "attempt-pass3"}

	store, err := sqlite.Open(ctx, sqlite.WithRoot(env.Home))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	if err := store.WithTx(ctx, func(tx core.StoreTx) error {
		return tx.CreateRun(ctx, core.Run{ID: run.RunID, Factory: "harness", State: core.RunQueued, Version: 1})
	}); err != nil {
		t.Fatalf("pre-create run: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}

	s := &shimEngine{}
	if err := s.Start(ctx, env, run); err == nil {
		t.Fatal("Start: want an error (run already exists), got nil")
	}

	if _, _, err := harness.LoadCommits(env.Home); !os.IsNotExist(err) {
		t.Fatalf("LoadCommits after a failed Start: want os.IsNotExist, got %v", err)
	}
}
