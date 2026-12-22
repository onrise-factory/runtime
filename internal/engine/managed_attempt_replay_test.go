package engine_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	tdbos "github.com/dbos-inc/dbos-transact-golang/dbos"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/engine"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

// openRootedStore opens a fresh on-disk Store tests can reopen Engines against.
func openRootedStore(t *testing.T) (string, core.Store) {
	t.Helper()
	root := t.TempDir()
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root))
	if err != nil {
		t.Fatalf("sqlite.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return root, store
}

// reopenAndRecover opens a fresh Engine over root and calls Recover, simulating a restart.
func reopenAndRecover(t *testing.T, root string, store core.Store, exec core.Executor) *engine.Engine {
	t.Helper()
	eng, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	return eng
}

func reopenAfterApprovalWait(t *testing.T, root string, store core.Store, exec core.Executor, attemptID string) *engine.Engine {
	t.Helper()
	eng, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	replayed := make(chan struct{}, 1)
	engine.SetWaitSignalDoneHookForTest(eng, func(id string, waiting bool) {
		if id == attemptID && waiting {
			replayed <- struct{}{}
		}
	})
	if err := eng.Recover(context.Background()); err != nil {
		_ = eng.Close()
		t.Fatalf("Recover: %v", err)
	}
	select {
	case <-replayed:
	case <-time.After(5 * time.Second):
		_ = eng.Close()
		t.Fatal("replay did not reach approval wait")
	}
	return eng
}

// pollUntil polls got, with a 2s bound, until it reports want.
func pollUntil(t *testing.T, want core.RunState, got func() core.RunState) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if g := got(); g == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("state = %q, want %q (timed out waiting)", got(), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestStart_AttemptAlreadyManaged_FailsClosedBeforeRunWorkflow(t *testing.T) {
	exec := &countedExecutor{}
	eng, store := newTestEngine(t, exec)
	run := createRun(t, store, "start-over-managed")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, 5); err != nil {
		t.Fatalf("bind: %v", err)
	}

	err := eng.Start(context.Background(), run.ID, attempt, "")
	if !errors.Is(err, engine.ErrManagedAttemptConflict) {
		t.Fatalf("Start over managed attempt: err = %v, want ErrManagedAttemptConflict", err)
	}
	if n := exec.calls.Load(); n != 0 {
		t.Fatalf("executor calls = %d, want 0 (RunWorkflow must never be reached)", n)
	}
}

// startParkedForAdmission starts run+attempt with gate, marks it managed (generation 33) before checkpointing so it parks; root lets a restart reopen it.
func startParkedForAdmission(t *testing.T, runName, gate string) (root string, eng *engine.Engine, store core.Store, run core.Run, attempt core.Attempt, exec *countedExecutor, startErr <-chan error) {
	t.Helper()
	root, store = openRootedStore(t)
	run = createRun(t, store, runName)
	attempt = core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	exec = &countedExecutor{}
	var err error
	eng, err = engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	engine.SetIntentRecordedHookForTest(eng, func(_, attemptID string) error {
		return engine.MarkManagedForTest(context.Background(), eng, attemptID, 33)
	})

	ch := make(chan error, 1)
	go func() { ch <- eng.Start(context.Background(), run.ID, attempt, gate) }()
	startErr = ch

	pollUntil(t, core.RunNeedsReconcile, func() core.RunState { return getRun(t, store, run.ID).State })
	if n := exec.calls.Load(); n != 0 {
		t.Fatalf("executor calls while parked = %d, want 0 (uncheckpointed step must never run unproven)", n)
	}
	return root, eng, store, run, attempt, exec, startErr
}

func TestRunAttempt_ManagedUnadmitted_ParksThenResumesOnceAdmitted(t *testing.T) {
	_, eng, store, run, attempt, exec, startErr := startParkedForAdmission(t, "managed-unadmitted-resumes", "")
	t.Cleanup(func() { _ = eng.Close() })

	if err := eng.AdmitManagedAttempt(context.Background(), string(attempt.ID), 33); err != nil {
		t.Fatalf("AdmitManagedAttempt: %v", err)
	}
	select {
	case err := <-startErr:
		if err != nil {
			t.Fatalf("Start after admission: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Start never resumed after admission")
	}
	if n := exec.calls.Load(); n != 1 {
		t.Fatalf("executor calls after admission = %d, want 1 (the real, deferred step actually ran)", n)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunSucceeded {
		t.Fatalf("run state after admission = %q, want %q", got, core.RunSucceeded)
	}
}

func TestCancel_ManagedAttemptParkedForAdmission_ReachesCancelledWithin1s(t *testing.T) {
	_, eng, store, run, attempt, _, startErr := startParkedForAdmission(t, "managed-unadmitted-cancelled", "")
	t.Cleanup(func() { _ = eng.Close() })

	waiting := getRun(t, store, run.ID)
	start := time.Now()
	if err := eng.Cancel(context.Background(), run.ID, attempt, waiting.Version); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("Cancel took %v, want <= 1s", elapsed)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunCancelled {
		t.Fatalf("run state after Cancel = %q, want %q", got, core.RunCancelled)
	}
	select {
	case err := <-startErr:
		_ = err // Cancel's direct Store write already set RunCancelled; this only proves Start's goroutine unblocked.
	case <-time.After(time.Second):
		t.Fatal("Start's blocked goroutine never returned after Cancel")
	}
}

// TestRunAttempt_ManagedUnadmittedGated_ReachesWaitingApprovalAndSurvivesRestart proves the gated case reaches RunWaitingApproval legally, and a restart demands fresh proof again.
func TestRunAttempt_ManagedUnadmittedGated_ReachesWaitingApprovalAndSurvivesRestart(t *testing.T) {
	root, first, store, run, attempt, exec1, startErr := startParkedForAdmission(t, "managed-gated-unadmitted-restart", "g1")

	if err := first.AdmitManagedAttempt(context.Background(), string(attempt.ID), 33); err != nil {
		t.Fatalf("AdmitManagedAttempt: %v", err)
	}
	select {
	case err := <-startErr:
		if err != nil {
			t.Fatalf("Start after admission: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Start never resumed after admission")
	}
	if n := exec1.calls.Load(); n != 1 {
		t.Fatalf("executor calls after admission = %d, want 1", n)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunWaitingApproval {
		t.Fatalf("run state after admission = %q, want %q (not a DBOS terminal ERROR)", got, core.RunWaitingApproval)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close (first): %v", err)
	}

	exec2 := &countedExecutor{}
	second := reopenAfterApprovalWait(t, root, store, exec2, string(attempt.ID))
	t.Cleanup(func() { _ = second.Close() })
	if status, serr := engine.AttemptWorkflowStatusForTest(second, string(attempt.ID)); serr != nil {
		t.Fatalf("AttemptWorkflowStatusForTest: %v", serr)
	} else if status != tdbos.WorkflowStatusPending {
		t.Fatalf("DBOS workflow status after restart = %q, want %q", status, tdbos.WorkflowStatusPending)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunWaitingApproval {
		t.Fatalf("run state after restart = %q, want unchanged %q", got, core.RunWaitingApproval)
	}

	// Fresh proof is mandatory again, even though the step already ran.
	if err := second.Send(context.Background(), run.ID, "g1", string(attempt.ID), "alice", true); !errors.Is(err, engine.ErrManagedAttemptUnproven) {
		t.Fatalf("Send before readmission: err = %v, want ErrManagedAttemptUnproven", err)
	}
	if _, _, decided, derr := engine.DecidedDecisionForTest(context.Background(), second, string(attempt.ID)); derr != nil {
		t.Fatalf("DecidedDecisionForTest: %v", derr)
	} else if decided {
		t.Fatal("decision was reserved despite Send's managed guard refusing it")
	}

	if err := second.AdmitManagedAttempt(context.Background(), string(attempt.ID), 99); !errors.Is(err, engine.ErrManagedAttemptGenerationMismatch) {
		t.Fatalf("AdmitManagedAttempt with wrong generation: err = %v, want ErrManagedAttemptGenerationMismatch", err)
	}
	if err := second.AdmitManagedAttempt(context.Background(), string(attempt.ID), 33); err != nil {
		t.Fatalf("AdmitManagedAttempt (readmission): %v", err)
	}
	if err := second.Send(context.Background(), run.ID, "g1", string(attempt.ID), "alice", true); err != nil {
		t.Fatalf("Send after readmission: %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, run.ID).State })
	if n := exec2.calls.Load(); n != 0 {
		t.Fatalf("executor calls on second instance = %d, want 0 (no stale re-execution)", n)
	}
	if n, cerr := engine.CountApprovalNotificationsForTest(context.Background(), second, string(attempt.ID)); cerr != nil {
		t.Fatalf("CountApprovalNotificationsForTest: %v", cerr)
	} else if n != 1 {
		t.Fatalf("approval notifications = %d, want 1 (exactly once)", n)
	}
}

// TestRecover_ManagedAttemptMissingWorkflow_MovesToNeedsReconcile proves Recover parks a workflow-less managed attempt, then dispatches it once admitted.
func TestRecover_ManagedAttemptMissingWorkflow_MovesToNeedsReconcile(t *testing.T) {
	root, store := openRootedStore(t)
	run := createRun(t, store, "recover-managed-missing")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	exec1 := &countedExecutor{}
	first, err := engine.Open(context.Background(), root, store, exec1)
	if err != nil {
		t.Fatalf("engine.Open (first): %v", err)
	}
	if err := engine.BindManagedAttemptForTest(context.Background(), first, run.ID, attempt, 9); err != nil {
		t.Fatalf("bind: %v", err)
	}
	if err := first.Recover(context.Background()); err != nil {
		t.Fatalf("Recover (first): %v", err)
	}
	if n := exec1.calls.Load(); n != 0 {
		t.Fatalf("executor calls after first Recover = %d, want 0", n)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunNeedsReconcile {
		t.Fatalf("run state after first Recover = %q, want %q", got, core.RunNeedsReconcile)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close (first): %v", err)
	}

	// A restart must be idempotent.
	exec2 := &countedExecutor{}
	second := reopenAndRecover(t, root, store, exec2)
	t.Cleanup(func() { _ = second.Close() })
	if n := exec2.calls.Load(); n != 0 {
		t.Fatalf("executor calls after second Recover = %d, want 0", n)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunNeedsReconcile {
		t.Fatalf("run state after restart = %q, want unchanged %q", got, core.RunNeedsReconcile)
	}

	// Real admission changes the outcome.
	if err := second.AdmitManagedAttempt(context.Background(), string(attempt.ID), 9); err != nil {
		t.Fatalf("AdmitManagedAttempt: %v", err)
	}
	if err := second.Recover(context.Background()); err != nil {
		t.Fatalf("Recover (after admission): %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, run.ID).State })
	if n := exec2.calls.Load(); n != 1 {
		t.Fatalf("executor calls after admission = %d, want 1 (dispatched and actually ran)", n)
	}
}

func TestRecover_ManagedAttemptMissingWorkflowAlreadyTerminal_LeftUntouched(t *testing.T) {
	eng, store := newTestEngine(t, &countedExecutor{})
	run := createRun(t, store, "recover-managed-missing-terminal")
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	if err := eng.Cancel(context.Background(), run.ID, attempt, 1); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunCancelled {
		t.Fatalf("run state after Cancel = %q, want %q", got, core.RunCancelled)
	}

	if err := engine.BindManagedAttemptForTest(context.Background(), eng, run.ID, attempt, 9); err != nil {
		t.Fatalf("bind: %v", err)
	}
	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunCancelled {
		t.Fatalf("run state after Recover = %q, want unchanged %q", got, core.RunCancelled)
	}
}

// startManagedMidFlight starts run+attempt with gate "g1", marks it managed, and closes that Engine.
func startManagedMidFlight(t *testing.T, root string, store core.Store, runName string) (core.Run, core.Attempt) {
	t.Helper()
	run := createRun(t, store, runName)
	attempt := core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	exec := &countedExecutor{}
	first, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open (first): %v", err)
	}
	if err := first.Start(context.Background(), run.ID, attempt, "g1"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunWaitingApproval {
		t.Fatalf("run state after Start = %q, want %q", got, core.RunWaitingApproval)
	}
	if n := exec.calls.Load(); n != 1 {
		t.Fatalf("executor calls after Start = %d, want 1", n)
	}
	if err := engine.MarkManagedForTest(context.Background(), first, string(attempt.ID), 13); err != nil {
		t.Fatalf("MarkManagedForTest: %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close (first): %v", err)
	}
	return run, attempt
}

// assertReplayStaysParked recovers over root and asserts the step never reruns and the run stays waiting_approval.
func assertReplayStaysParked(t *testing.T, root string, store core.Store, runID, attemptID, label string) *engine.Engine {
	t.Helper()
	exec := &countedExecutor{}
	eng, err := engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open (%s): %v", label, err)
	}
	replayed := make(chan struct{}, 1)
	engine.SetWaitSignalDoneHookForTest(eng, func(id string, waiting bool) {
		if id == attemptID && waiting {
			replayed <- struct{}{}
		}
	})
	if err := eng.Recover(context.Background()); err != nil {
		t.Fatalf("Recover (%s): %v", label, err)
	}
	select {
	case <-replayed:
	case <-time.After(5 * time.Second):
		t.Fatalf("replay (%s) did not reach approval wait", label)
	}
	if n := exec.calls.Load(); n != 0 {
		t.Fatalf("executor calls after %s = %d, want 0 (managed attempt must never resume its step without proof)", label, n)
	}
	if got := getRun(t, store, runID).State; got != core.RunWaitingApproval {
		t.Fatalf("run state after %s = %q, want unchanged %q", label, got, core.RunWaitingApproval)
	}
	return eng
}

// TestRecover_ManagedAttemptMidFlightReplay_StaysPendingWithoutRunningStep proves a PENDING workflow resumes its Recv like an unmanaged wait, idempotently across a restart.
func TestRecover_ManagedAttemptMidFlightReplay_StaysPendingWithoutRunningStep(t *testing.T) {
	root, store := openRootedStore(t)
	run, attempt := startManagedMidFlight(t, root, store, "recover-managed-midflight")

	second := assertReplayStaysParked(t, root, store, run.ID, string(attempt.ID), "replay")
	status, err := engine.AttemptWorkflowStatusForTest(second, string(attempt.ID))
	if err != nil {
		t.Fatalf("AttemptWorkflowStatusForTest: %v", err)
	}
	if status != tdbos.WorkflowStatusPending {
		t.Fatalf("DBOS workflow status after replay = %q, want %q (recoverable, not terminal)", status, tdbos.WorkflowStatusPending)
	}
	if err := second.Close(); err != nil {
		t.Fatalf("Close (second): %v", err)
	}

	third := assertReplayStaysParked(t, root, store, run.ID, string(attempt.ID), "second restart")
	t.Cleanup(func() { _ = third.Close() })
}

func TestWaitForEvent_ManagedAttemptMidFlight_TimesOutRatherThanReportingDone(t *testing.T) {
	root, store := openRootedStore(t)
	run, attempt := startManagedMidFlight(t, root, store, "wait-managed-midflight")

	second, err := engine.Open(context.Background(), root, store, &countedExecutor{})
	if err != nil {
		t.Fatal(err)
	}
	replayed := make(chan struct{}, 1)
	engine.SetWaitSignalDoneHookForTest(second, func(id string, waiting bool) {
		if id == string(attempt.ID) && waiting {
			replayed <- struct{}{}
		}
	})
	if err := second.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close() })
	select {
	case <-replayed:
	case <-time.After(5 * time.Second):
		t.Fatal("replay did not emit waiting approval")
	}

	if err := second.WaitForEvent(context.Background(), run.ID, string(attempt.ID)); err == nil {
		t.Fatal("WaitForEvent on an already-settled parked attempt: want a timeout error, got nil (falsely reported done)")
	}
	if got := getRun(t, store, run.ID).State; got != core.RunWaitingApproval {
		t.Fatalf("run state after WaitForEvent = %q, want unchanged %q", got, core.RunWaitingApproval)
	}
}

func TestWaitForEvent_ManagedAttemptMidFlight_FreshApprovalWaitReturnsNil(t *testing.T) {
	root, store := openRootedStore(t)
	run, attempt := startManagedMidFlight(t, root, store, "wait-managed-fresh")
	second, err := engine.Open(context.Background(), root, store, &countedExecutor{})
	if err != nil {
		t.Fatal(err)
	}
	arrived := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseWait := func() { releaseOnce.Do(func() { close(release) }) }
	registered := make(chan struct{}, 1)
	engine.SetWaitSignalHookForTest(second, func(id string, waiting bool) {
		if id == string(attempt.ID) && waiting {
			close(arrived)
			<-release
		}
	})
	engine.SetWaitRegisteredHookForTest(second, func(id string) {
		if id == string(attempt.ID) {
			registered <- struct{}{}
		}
	})
	defer func() { releaseWait(); _ = second.Close() }()
	if err := second.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("replay did not reach approval wait")
	}
	result := make(chan error, 1)
	go func() { result <- second.WaitForEvent(context.Background(), run.ID, string(attempt.ID)) }()
	select {
	case <-registered:
	case <-time.After(5 * time.Second):
		t.Fatal("WaitForEvent did not register")
	}
	releaseWait()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("fresh approval wait = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("WaitForEvent did not return")
	}
	if got := getRun(t, store, run.ID).State; got != core.RunWaitingApproval {
		t.Fatalf("run state = %q", got)
	}
}

// startManagedWithGate starts run+attempt with gate "g1" then marks it managed.
func startManagedWithGate(t *testing.T, runName string, generation uint64) (eng *engine.Engine, store core.Store, run core.Run, attempt core.Attempt, exec *countedExecutor) {
	t.Helper()
	root, store := openRootedStore(t)
	run = createRun(t, store, runName)
	attempt = core.Attempt{ID: core.NewAttemptID(), StartedAt: time.Now().UTC()}

	exec = &countedExecutor{}
	var err error
	eng, err = engine.Open(context.Background(), root, store, exec)
	if err != nil {
		t.Fatalf("engine.Open: %v", err)
	}
	t.Cleanup(func() { _ = eng.Close() })
	if err := eng.Start(context.Background(), run.ID, attempt, "g1"); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if err := engine.MarkManagedForTest(context.Background(), eng, string(attempt.ID), generation); err != nil {
		t.Fatalf("MarkManagedForTest: %v", err)
	}
	return eng, store, run, attempt, exec
}

// TestSend_ManagedAttemptMidFlight_RefusesThenSucceedsOnceAdmitted proves Send refuses before reserving, then succeeds once admitted, no duplicate notification.
func TestSend_ManagedAttemptMidFlight_RefusesThenSucceedsOnceAdmitted(t *testing.T) {
	eng, store, run, attempt, exec := startManagedWithGate(t, "send-managed-midflight", 21)

	err := eng.Send(context.Background(), run.ID, "g1", string(attempt.ID), "alice", true)
	if !errors.Is(err, engine.ErrManagedAttemptUnproven) {
		t.Fatalf("Send before admission: err = %v, want ErrManagedAttemptUnproven", err)
	}
	if _, _, decided, derr := engine.DecidedDecisionForTest(context.Background(), eng, string(attempt.ID)); derr != nil {
		t.Fatalf("DecidedDecisionForTest: %v", derr)
	} else if decided {
		t.Fatal("decision was reserved despite Send's managed guard refusing it")
	}

	if err := eng.AdmitManagedAttempt(context.Background(), string(attempt.ID), 21); err != nil {
		t.Fatalf("AdmitManagedAttempt: %v", err)
	}
	if err := eng.Send(context.Background(), run.ID, "g1", string(attempt.ID), "alice", true); err != nil {
		t.Fatalf("Send after admission: %v", err)
	}
	pollUntil(t, core.RunSucceeded, func() core.RunState { return getRun(t, store, run.ID).State })
	if n := exec.calls.Load(); n != 1 {
		t.Fatalf("executor calls = %d, want 1 (step never re-run)", n)
	}
	if n, cerr := engine.CountApprovalNotificationsForTest(context.Background(), eng, string(attempt.ID)); cerr != nil {
		t.Fatalf("CountApprovalNotificationsForTest: %v", cerr)
	} else if n != 1 {
		t.Fatalf("approval notifications = %d, want 1 (no duplicate delivery)", n)
	}
}

func TestSend_ConcurrentOnManagedAttempt_BothRefuseNothingReserved(t *testing.T) {
	eng, _, run, attempt, exec := startManagedWithGate(t, "send-managed-concurrent", 44)

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = eng.Send(context.Background(), run.ID, "g1", string(attempt.ID), "alice", true)
		}(i)
	}
	wg.Wait()

	for i, serr := range errs {
		if !errors.Is(serr, engine.ErrManagedAttemptUnproven) {
			t.Fatalf("Send[%d]: err = %v, want ErrManagedAttemptUnproven", i, serr)
		}
	}
	if _, _, decided, derr := engine.DecidedDecisionForTest(context.Background(), eng, string(attempt.ID)); derr != nil {
		t.Fatalf("DecidedDecisionForTest: %v", derr)
	} else if decided {
		t.Fatal("decision was reserved despite both concurrent Sends being refused")
	}
	if n := exec.calls.Load(); n != 1 {
		t.Fatalf("executor calls = %d, want 1 (step never re-run)", n)
	}
}

func TestCancel_ManagedAttemptMidFlight_ReachesCancelledWithin1s(t *testing.T) {
	root, store := openRootedStore(t)
	run, attempt := startManagedMidFlight(t, root, store, "cancel-managed-midflight")

	second := reopenAfterApprovalWait(t, root, store, &countedExecutor{}, string(attempt.ID))
	t.Cleanup(func() { _ = second.Close() })

	waiting := getRun(t, store, run.ID)
	start := time.Now()
	if err := second.Cancel(context.Background(), run.ID, attempt, waiting.Version); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("Cancel took %v, want <= 1s", elapsed)
	}
	if got := getRun(t, store, run.ID).State; got != core.RunCancelled {
		t.Fatalf("run state after Cancel = %q, want %q", got, core.RunCancelled)
	}
}
