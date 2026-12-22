//go:build linux || darwin

package engine_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/ownership"
)

// TestBindManagedAttempt_BindsOwnershipPrimitivesGeneration proves the
// generation this package binds is the attempt's own, externally minted
// ownership generation (internal/ownership's Record.Generation), not a
// value this package invents itself: it reserves a real ownership record
// for an attempt directory, then binds the engine's own managed marker
// to exactly the generation that record reserved.
func TestBindManagedAttempt_BindsOwnershipPrimitivesGeneration(t *testing.T) {
	eng, store := newTestEngine(t, &countedExecutor{})
	run := createRun(t, store, "managed-ownership-reuse")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	dir := filepath.Join(t.TempDir(), string(attempt.ID))
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	record := ownership.Record{
		Attempt:     filepath.Base(dir),
		Generation:  99,
		Nonce:       "launch-token",
		HelperPID:   os.Getpid(),
		HelperStart: time.Now().Unix(),
	}
	if err := ownership.Reserve(context.Background(), dir, record); err != nil {
		t.Fatalf("ownership.Reserve: %v", err)
	}

	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, record.Generation); err != nil {
		t.Fatalf("BindManagedAttemptForTest: %v", err)
	}

	managed, generation, err := engine.ManagedAttemptForTest(context.Background(), eng, string(attempt.ID))
	if err != nil {
		t.Fatalf("ManagedAttemptForTest: %v", err)
	}
	if !managed || generation != record.Generation {
		t.Fatalf("managed=%v generation=%d, want managed=true generation=%d (from ownership.Record)", managed, generation, record.Generation)
	}
}
