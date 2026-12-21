package engine_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

type countedExecutor struct{ calls atomic.Int32 }

func (e *countedExecutor) Run(context.Context, core.StepInput) (core.StepResult, error) {
	e.calls.Add(1)
	return core.StepResult{Status: core.StepSucceeded}, nil
}

func awaitPrelaunchResult(t *testing.T, results <-chan error) error {
	t.Helper()
	select {
	case err := <-results:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("engine call did not return")
		return nil
	}
}

func TestPrelaunchRejectionBlocksMixedCallsAndPendingReplay(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	store, err := sqlite.Open(ctx, sqlite.WithRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	exec := &countedExecutor{}
	pending := createRun(t, store, "pending-prelaunch")
	pendingAttempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	first, err := engine.Open(ctx, root, store, exec)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Start(ctx, pending.ID, pendingAttempt, "approval"); err != nil {
		t.Fatal(err)
	}
	if got := getRun(t, store, pending.ID).State; got != core.RunWaitingApproval {
		t.Fatalf("pending state = %q", got)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	rejected := errors.New("prelaunch rejected")
	entered := make(chan struct{})
	release := make(chan struct{})
	var checks atomic.Int32
	blocked, err := engine.Open(ctx, root, store, exec, engine.WithPrelaunchCheck(func() error {
		checks.Add(1)
		close(entered)
		<-release
		return rejected
	}))
	if err != nil {
		t.Fatal(err)
	}
	blockedClosed := false
	t.Cleanup(func() {
		if !blockedClosed {
			_ = blocked.Close()
		}
	})
	newRun := createRun(t, store, "new-prelaunch")
	newAttempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	results := make(chan error, 3)
	go func() { results <- blocked.Recover(ctx) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("prelaunch check was not entered")
	}
	go func() { results <- blocked.WaitForEvent(ctx, pending.ID, string(pendingAttempt.ID)) }()
	go func() { results <- blocked.Start(ctx, newRun.ID, newAttempt, "") }()
	close(release)
	for range 3 {
		if err := awaitPrelaunchResult(t, results); !errors.Is(err, rejected) {
			t.Fatalf("mixed call error = %v, want rejection", err)
		}
	}
	if err := blocked.Recover(ctx); !errors.Is(err, rejected) {
		t.Fatalf("repeated Recover error = %v", err)
	}
	if err := blocked.WaitForEvent(ctx, pending.ID, string(pendingAttempt.ID)); !errors.Is(err, rejected) {
		t.Fatalf("repeated WaitForEvent error = %v", err)
	}
	if err := blocked.Start(ctx, newRun.ID, newAttempt, ""); !errors.Is(err, rejected) {
		t.Fatalf("repeated Start error = %v", err)
	}
	if got := checks.Load(); got != 1 {
		t.Fatalf("check calls = %d, want 1", got)
	}
	if got := exec.calls.Load(); got != 1 {
		t.Fatalf("executor calls = %d, want unchanged 1", got)
	}
	if got := getRun(t, store, pending.ID).State; got != core.RunWaitingApproval {
		t.Fatalf("pending state after rejection = %q", got)
	}
	if got := getRun(t, store, newRun.ID).State; got != core.RunRunning {
		t.Fatalf("new run state after intent = %q", got)
	}
	if err := blocked.Close(); err != nil {
		t.Fatal(err)
	}
	blockedClosed = true

	// A fresh Engine can replay the real pending workflow and deliver its approval.
	resumed, err := engine.Open(ctx, root, store, exec)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resumed.Close() }()
	if err := resumed.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if err := resumed.Send(ctx, pending.ID, "approval", string(pendingAttempt.ID), "alice", true); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for getRun(t, store, pending.ID).State != core.RunSucceeded {
		if time.Now().After(deadline) {
			t.Fatal("pending workflow did not resume after approval")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestPrelaunchApprovalOnceAndNilParity(t *testing.T) {
	for _, tc := range []struct {
		name     string
		approved bool
	}{
		{name: "nil"},
		{name: "approved", approved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			root := t.TempDir()
			store, err := sqlite.Open(ctx, sqlite.WithRoot(root))
			if err != nil {
				t.Fatal(err)
			}
			exec := &countedExecutor{}
			var calls atomic.Int32
			var check func() error
			if tc.approved {
				check = func() error { calls.Add(1); return nil }
			}
			eng, err := engine.Open(ctx, root, store, exec, engine.WithPrelaunchCheck(check))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = eng.Close() }()
			if err := eng.Recover(ctx); err != nil {
				t.Fatal(err)
			}
			run := createRun(t, store, "approved-prelaunch")
			attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
			if err := eng.Start(ctx, run.ID, attempt, ""); err != nil {
				t.Fatal(err)
			}
			if err := eng.WaitForEvent(ctx, run.ID, string(attempt.ID)); err != nil {
				t.Fatal(err)
			}
			if got := getRun(t, store, run.ID).State; got != core.RunSucceeded {
				t.Fatalf("run state = %q", got)
			}
			wantCalls := int32(0)
			if tc.approved {
				wantCalls = 1
			}
			if got := calls.Load(); got != wantCalls {
				t.Fatalf("check calls = %d, want %d", got, wantCalls)
			}
			if got := exec.calls.Load(); got != 1 {
				t.Fatalf("executor calls = %d", got)
			}
		})
	}
}
