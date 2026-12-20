// Package contracttest exports a portable test suite any core.Store
// implementation can run against itself.
package contracttest

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
)

// StoreFactory returns a fresh, empty core.Store for one subtest. Called
// once per subtest RunStore registers; the returned Store (and anything
// it owns) is torn down via t.Cleanup registered inside the factory
// itself, not by RunStore.
type StoreFactory func(t *testing.T) core.Store

func newTestRun(id string) core.Run {
	return core.Run{
		ID:           id,
		Factory:      "example-factory",
		State:        core.RunQueued,
		CreatedAt:    time.Now().UTC().Truncate(time.Second),
		SandboxLevel: 2,
		Version:      1,
	}
}

// RunStore runs the Store/StoreTx contract as subtests of t, using t.Run,
// against stores newStore constructs.
func RunStore(t *testing.T, newStore StoreFactory) {
	t.Helper()

	t.Run("CreateRun_GetRun_RoundTrip", func(t *testing.T) {
		store := newStore(t)
		run := newTestRun("run-round-trip")

		err := store.WithTx(context.Background(), func(tx core.StoreTx) error {
			return tx.CreateRun(context.Background(), run)
		})
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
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
		if got != run {
			t.Errorf("GetRun = %+v, want %+v", got, run)
		}
	})

	// CreateRun_SandboxLevelSurvivesConfigChange documents AC6's "never
	// re-read from config" as a structural property of this package:
	// no config is involved anywhere in this path (the store package
	// never imports internal/config), so a run's stored SandboxLevel
	// cannot change after CreateRun, no matter how many times -- or
	// through how many other writes to the run -- it is read back.
	t.Run("CreateRun_SandboxLevelSurvivesConfigChange", func(t *testing.T) {
		store := newStore(t)
		run := newTestRun("run-sandbox-level")
		run.SandboxLevel = 2

		err := store.WithTx(context.Background(), func(tx core.StoreTx) error {
			return tx.CreateRun(context.Background(), run)
		})
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}

		readSandboxLevel := func() int {
			t.Helper()
			var got core.Run
			err := store.WithTx(context.Background(), func(tx core.StoreTx) error {
				var err error
				got, err = tx.GetRun(context.Background(), run.ID)
				return err
			})
			if err != nil {
				t.Fatalf("GetRun: %v", err)
			}
			return got.SandboxLevel
		}

		if got := readSandboxLevel(); got != 2 {
			t.Fatalf("SandboxLevel after CreateRun = %d, want 2", got)
		}

		err = store.WithTx(context.Background(), func(tx core.StoreTx) error {
			return tx.UpdateRunState(context.Background(), run.ID, run.Version, core.RunRunning)
		})
		if err != nil {
			t.Fatalf("UpdateRunState: %v", err)
		}

		if got := readSandboxLevel(); got != 2 {
			t.Errorf("SandboxLevel after an unrelated UpdateRunState = %d, want unchanged 2", got)
		}
	})

	t.Run("CreateRun_EnforcesRunQueued", func(t *testing.T) {
		store := newStore(t)

		// core.StoreTx.CreateRun's godoc says it creates a new run in
		// RunQueued: an empty State is accepted and stored as RunQueued.
		emptyState := newTestRun("run-empty-state")
		emptyState.State = ""
		err := store.WithTx(context.Background(), func(tx core.StoreTx) error {
			return tx.CreateRun(context.Background(), emptyState)
		})
		if err != nil {
			t.Fatalf("CreateRun (empty State): %v", err)
		}

		var got core.Run
		err = store.WithTx(context.Background(), func(tx core.StoreTx) error {
			var err error
			got, err = tx.GetRun(context.Background(), emptyState.ID)
			return err
		})
		if err != nil {
			t.Fatalf("GetRun: %v", err)
		}
		if got.State != core.RunQueued {
			t.Errorf("GetRun.State = %s, want %s (empty State defaults to RunQueued)", got.State, core.RunQueued)
		}

		// Any other explicit initial state is rejected, and nothing is
		// written: not even the run itself.
		wrongState := newTestRun("run-wrong-state")
		wrongState.State = core.RunSucceeded
		err = store.WithTx(context.Background(), func(tx core.StoreTx) error {
			return tx.CreateRun(context.Background(), wrongState)
		})
		if err == nil {
			t.Fatal("CreateRun (State = RunSucceeded) = nil, want an error naming the rejected state")
		}
		if !strings.Contains(err.Error(), string(core.RunSucceeded)) {
			t.Errorf("CreateRun error = %v, want it to name the rejected state %q", err, core.RunSucceeded)
		}

		err = store.WithTx(context.Background(), func(tx core.StoreTx) error {
			_, err := tx.GetRun(context.Background(), wrongState.ID)
			return err
		})
		if err == nil || !errors.Is(err, core.ErrNotFound) {
			t.Errorf("GetRun after rejected CreateRun = %v, want errors.Is(err, core.ErrNotFound) (nothing should have been written)", err)
		}
	})

	t.Run("CreateRun_Twice_ReturnsAlreadyExists", func(t *testing.T) {
		store := newStore(t)
		run := newTestRun("run-duplicate")

		create := func() error {
			return store.WithTx(context.Background(), func(tx core.StoreTx) error {
				return tx.CreateRun(context.Background(), run)
			})
		}
		if err := create(); err != nil {
			t.Fatalf("CreateRun (first): %v", err)
		}
		err := create()
		if err == nil || !errors.Is(err, core.ErrAlreadyExists) {
			t.Fatalf("CreateRun (second) = %v, want errors.Is(err, core.ErrAlreadyExists)", err)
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
		if got != run {
			t.Errorf("after rejected duplicate CreateRun, run = %+v, want unchanged %+v", got, run)
		}
	})

	t.Run("GetRun_UnknownID_ReturnsNotFound", func(t *testing.T) {
		store := newStore(t)

		err := store.WithTx(context.Background(), func(tx core.StoreTx) error {
			_, err := tx.GetRun(context.Background(), "unknown-run")
			return err
		})
		if err == nil || !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("GetRun = %v, want errors.Is(err, core.ErrNotFound)", err)
		}
	})

	t.Run("UpdateRunState_InvalidTransition_ReturnsTypedErrorAndLeavesRunUnchanged", func(t *testing.T) {
		store := newStore(t)
		run := newTestRun("run-invalid-transition")

		err := store.WithTx(context.Background(), func(tx core.StoreTx) error {
			return tx.CreateRun(context.Background(), run)
		})
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}

		err = store.WithTx(context.Background(), func(tx core.StoreTx) error {
			return tx.UpdateRunState(context.Background(), run.ID, run.Version, core.RunSucceeded)
		})
		var invalidErr *core.InvalidTransitionError
		if err == nil || !errors.As(err, &invalidErr) {
			t.Fatalf("UpdateRunState = %v, want *core.InvalidTransitionError", err)
		}
		if invalidErr.From != core.RunQueued || invalidErr.To != core.RunSucceeded {
			t.Errorf("InvalidTransitionError = %+v, want From=%s To=%s", invalidErr, core.RunQueued, core.RunSucceeded)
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
		if got != run {
			t.Errorf("after invalid UpdateRunState, run = %+v, want unchanged %+v", got, run)
		}
	})

	t.Run("WithTx_RollbackOnError_LeavesNoPartialWrite", func(t *testing.T) {
		store := newStore(t)
		run := newTestRun("run-rollback")
		sentinel := errors.New("contracttest: deliberate rollback")

		err := store.WithTx(context.Background(), func(tx core.StoreTx) error {
			if err := tx.CreateRun(context.Background(), run); err != nil {
				return err
			}
			return sentinel
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("WithTx = %v, want sentinel error unchanged", err)
		}

		err = store.WithTx(context.Background(), func(tx core.StoreTx) error {
			_, err := tx.GetRun(context.Background(), run.ID)
			return err
		})
		if err == nil || !errors.Is(err, core.ErrNotFound) {
			t.Fatalf("GetRun after rollback = %v, want errors.Is(err, core.ErrNotFound)", err)
		}
	})

	t.Run("RecordAttemptIntent_Twice_BothReturnNil", func(t *testing.T) {
		store := newStore(t)
		run := newTestRun("run-attempt-intent")

		err := store.WithTx(context.Background(), func(tx core.StoreTx) error {
			return tx.CreateRun(context.Background(), run)
		})
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}

		attempt := core.Attempt{
			ID:         core.NewAttemptID(),
			BaseCommit: "0123456789012345678901234567890123456789",
			StartedAt:  time.Now().UTC().Truncate(time.Second),
		}

		for i := 0; i < 2; i++ {
			err = store.WithTx(context.Background(), func(tx core.StoreTx) error {
				return tx.RecordAttemptIntent(context.Background(), run.ID, attempt)
			})
			if err != nil {
				t.Fatalf("RecordAttemptIntent (call %d): %v", i+1, err)
			}
		}

		err = store.WithTx(context.Background(), func(tx core.StoreTx) error {
			_, err := tx.GetRun(context.Background(), run.ID)
			return err
		})
		if err != nil {
			t.Fatalf("GetRun after RecordAttemptIntent: %v", err)
		}
	})

	t.Run("UpdateRunState_TwentyConcurrentWriters_OneWinsNineteenConflict", func(t *testing.T) {
		store := newStore(t)
		run := newTestRun("run-conflict")

		err := store.WithTx(context.Background(), func(tx core.StoreTx) error {
			return tx.CreateRun(context.Background(), run)
		})
		if err != nil {
			t.Fatalf("CreateRun: %v", err)
		}

		const writers = 20
		var (
			wg          sync.WaitGroup
			mu          sync.Mutex
			nilCount    int
			conflicts   int
			otherErrors []error
		)
		wg.Add(writers)
		for i := 0; i < writers; i++ {
			go func() {
				defer wg.Done()
				// All 20 goroutines deliberately share one ctx value
				// (as real callers commonly do: context.Background(),
				// or one request ctx fanned out to several goroutines)
				// to prove concurrent, unrelated WithTx calls never
				// collide just because they share a ctx.
				ctx := context.Background()
				err := store.WithTx(ctx, func(tx core.StoreTx) error {
					return tx.UpdateRunState(ctx, run.ID, run.Version, core.RunRunning)
				})

				mu.Lock()
				defer mu.Unlock()
				switch {
				case err == nil:
					nilCount++
				case isConflictError(err):
					conflicts++
				default:
					otherErrors = append(otherErrors, err)
				}
			}()
		}
		wg.Wait()

		if len(otherErrors) > 0 {
			t.Fatalf("unexpected errors: %v", otherErrors)
		}
		if nilCount != 1 {
			t.Errorf("nil results = %d, want 1", nilCount)
		}
		if conflicts != writers-1 {
			t.Errorf("*core.ConflictError results = %d, want %d", conflicts, writers-1)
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
		if got.Version != run.Version+1 {
			t.Errorf("Version = %d, want %d", got.Version, run.Version+1)
		}
		if got.State != core.RunRunning {
			t.Errorf("State = %s, want %s", got.State, core.RunRunning)
		}
	})
}

func isConflictError(err error) bool {
	var conflictErr *core.ConflictError
	return errors.As(err, &conflictErr)
}
