package engine_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

// TestSend_SequentialAndConcurrentDuplicates_ExactlyOneDBOSMessage is a
// cross-review regression test (fix round 4 pass 2, issue 3): a decision
// already reserved (Decided=true) but not yet confirmed delivered must
// still resolve to at most one DBOS message, even when many identical
// Sends race the delivery itself, and any later identical Send — once
// delivery is confirmed — must be a true no-op that never touches DBOS
// again. The ground truth is DBOS's own notifications table, not this
// package's own Store check-attempt rows, which only recorded the
// decision's eventual effect, not how many messages DBOS actually got.
func TestSend_SequentialAndConcurrentDuplicates_ExactlyOneDBOSMessage(t *testing.T) {
	root := t.TempDir()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	eng, err := engine.Open(context.Background(), root, store, &fakeExecutor{result: core.StepResult{Status: core.StepSucceeded}})
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	defer func() { _ = eng.Close() }()

	run := createRun(t, store, "run-dup-messages")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	startDone := make(chan error, 1)
	go func() { startDone <- eng.Start(context.Background(), run.ID, attempt, "g1") }()
	if err := <-startDone; err != nil {
		t.Fatalf("Start: %v", err)
	}

	// N identical Sends, racing each other while the run is (or may
	// still be) waiting_approval: at most one of these may reserve the
	// decision, but every one of them -- including every loser that
	// observes Decided=true before delivery is confirmed -- runs the
	// same "deliver this decision" path.
	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	wg.Add(n)
	for i := range n {
		go func(i int) {
			defer wg.Done()
			errs[i] = eng.Send(context.Background(), run.ID, "g1", string(attempt.ID), "alice", true)
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("Send[%d]: err = %v, want nil", i, err)
		}
	}

	// More identical Sends, now strictly sequential and (likely) after
	// delivery has already been confirmed: still no new message.
	for i := range 3 {
		if err := eng.Send(context.Background(), run.ID, "g1", string(attempt.ID), "alice", true); err != nil {
			t.Errorf("sequential duplicate Send[%d]: err = %v, want nil", i, err)
		}
	}

	deadline := time.Now().Add(2 * time.Second)
	for {
		got := getRun(t, store, run.ID)
		if got.State == core.RunSucceeded {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("run state = %q, want %q", got.State, core.RunSucceeded)
		}
		time.Sleep(5 * time.Millisecond)
	}

	n2, err := engine.CountApprovalNotificationsForTest(context.Background(), eng, string(attempt.ID))
	if err != nil {
		t.Fatalf("CountApprovalNotificationsForTest: %v", err)
	}
	if n2 != 1 {
		t.Errorf("DBOS notifications for attempt %s approval topic = %d, want 1", attempt.ID, n2)
	}
}
