package engine_test

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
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
	t.Cleanup(func() { _ = store.Close() })
	exec := &countedExecutor{}
	pending := createRun(t, store, "pending-prelaunch")
	pendingAttempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	first, err := engine.Open(ctx, root, store, exec)
	if err != nil {
		t.Fatal(err)
	}
	firstClosed := false
	t.Cleanup(func() {
		if !firstClosed {
			_ = first.Close()
		}
	})
	if err := first.Start(ctx, pending.ID, pendingAttempt, "approval"); err != nil {
		t.Fatal(err)
	}
	if got := getRun(t, store, pending.ID).State; got != core.RunWaitingApproval {
		t.Fatalf("pending state = %q", got)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	firstClosed = true
	dbosDB, err := sql.Open("sqlite", filepath.Join(root, "onrise.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbosDB.Close() })
	workflowStatus := func() (string, sql.NullString) {
		t.Helper()
		var status string
		var queue sql.NullString
		if err := dbosDB.QueryRowContext(ctx, "SELECT status, queue_name FROM workflow_status WHERE workflow_uuid = ?", string(pendingAttempt.ID)).Scan(&status, &queue); err != nil {
			t.Fatal(err)
		}
		return status, queue
	}
	if status, queue := workflowStatus(); status != "PENDING" || queue.Valid {
		t.Fatalf("pending workflow before check = status %q, queue %q", status, queue.String)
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
	var releaseOnce sync.Once
	releaseCheck := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(releaseCheck)
	arrived := make(chan struct{}, 3)
	engine.SetLaunchAttemptHookForTest(blocked, func() {
		select {
		case arrived <- struct{}{}:
		default:
		}
	})
	newRun := createRun(t, store, "new-prelaunch")
	newAttempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}
	// Queue approval before any Launch. A replay during this Engine's
	// rejected launch can consume it and finish the pending workflow.
	if err := blocked.Send(ctx, pending.ID, "approval", string(pendingAttempt.ID), "alice", true); err != nil {
		t.Fatal(err)
	}

	results := make(chan error, 3)
	go func() { results <- blocked.Recover(ctx) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("prelaunch check was not entered")
	}
	<-arrived // Recover reached the boundary and is holding the check.
	go func() { results <- blocked.WaitForEvent(ctx, pending.ID, string(pendingAttempt.ID)) }()
	go func() { results <- blocked.Start(ctx, newRun.ID, newAttempt, "") }()
	for range 2 {
		select {
		case <-arrived:
		case <-time.After(5 * time.Second):
			t.Fatal("Start or WaitForEvent did not reach the launch boundary")
		}
	}
	// All three callers reached the launch boundary. With Recover's check
	// still held, neither concurrent caller may return or start a replay.
	select {
	case err := <-results:
		t.Fatalf("engine call returned before the prelaunch decision: %v", err)
	case <-time.After(250 * time.Millisecond):
	}
	if got := getRun(t, store, pending.ID).State; got != core.RunWaitingApproval {
		t.Fatalf("pending state before check release = %q", got)
	}
	if status, queue := workflowStatus(); status != "PENDING" || queue.Valid {
		t.Fatalf("pending workflow requeued before check release: status %q, queue %q", status, queue.String)
	}
	releaseCheck()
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
	if status, queue := workflowStatus(); status != "PENDING" || queue.Valid {
		t.Fatalf("rejected launch requeued pending workflow: status %q, queue %q", status, queue.String)
	}
	if got := getRun(t, store, pending.ID).State; got != core.RunWaitingApproval {
		t.Fatalf("pending workflow replayed during rejected launch: state = %q", got)
	}

	// A fresh Engine can replay the pending workflow and consume the queued approval.
	resumed, err := engine.Open(ctx, root, store, exec)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resumed.Close() }()
	if err := resumed.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for getRun(t, store, pending.ID).State != core.RunSucceeded {
		if time.Now().After(deadline) {
			t.Fatal("pending workflow did not resume after approval")
		}
		time.Sleep(5 * time.Millisecond)
	}
	for getRun(t, store, newRun.ID).State != core.RunSucceeded {
		if time.Now().After(deadline) {
			t.Fatal("intent-only run was not recovered")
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
