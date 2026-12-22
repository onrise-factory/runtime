//go:build linux || darwin

package procs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/ownership"
)

func fencedAttempt(t *testing.T) (string, ownership.Record) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "attempt")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir, ownership.Record{Attempt: "attempt", Generation: 1, Nonce: "test-nonce"}
}

func TestFencedLaunchRecoveryWinsDelayedStart(t *testing.T) {
	dir, permit := fencedAttempt(t)
	marker := filepath.Join(t.TempDir(), "started")
	agent := helperCommand("mark-start")
	agent.Env = append(agent.Env, startMarkerEnv+"="+marker)
	entered, release := make(chan struct{}), make(chan struct{})
	beforeLaunchAuthorization = func() { close(entered); <-release }
	defer func() { beforeLaunchAuthorization = nil }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	type result struct {
		h   *LaunchHandle
		err error
	}
	done := make(chan result, 1)
	go func() {
		h, err := LaunchFenced(ctx, helperCommand("waitability-child-fast"), agent, dir, permit)
		done <- result{h, err}
	}()
	<-entered
	decision, err := ownership.Recover(ctx, dir)
	if err != nil || decision != ownership.FencedDecision {
		t.Fatalf("recovery: %v %v", decision, err)
	}
	close(release)
	r := <-done
	if r.h == nil || r.err == nil {
		t.Fatalf("launch: %v %v", r.h, r.err)
	}
	defer r.h.Close()
	if _, err := r.h.ResolveStartup(ctx); err == nil {
		t.Fatal("stale launch authorized")
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("agent side effect: %v", err)
	}
	if decision, err := ownership.Recover(ctx, dir); decision != ownership.FencedDecision || err != nil {
		t.Fatalf("durable fence: %v %v", decision, err)
	}
}

func TestFencedLaunchPersistsBeforeSpawnAndReleasesLock(t *testing.T) {
	dir, permit := fencedAttempt(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h, err := LaunchFenced(ctx, helperCommand("waitability-child-fast"), helperCommand("waitability-child-delay"), dir, permit)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	lock, err := ownership.Acquire(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	record, err := lock.Read()
	_ = lock.Close()
	if err != nil || record.Phase != ownership.RunningPhase || record.AgentPID != h.Identity().PID || record.HelperPID <= 0 || record.HelperStart == 0 {
		t.Fatalf("running evidence: %+v %v", record, err)
	}
	if decision, err := ownership.Recover(ctx, dir); decision != ownership.Reconcile || !errors.Is(err, ownership.ErrReconciliationRequired) {
		t.Fatalf("recovery: %v %v", decision, err)
	}
	if code, err := h.Wait(ctx); code != 0 || err != nil {
		t.Fatalf("wait: %d %v", code, err)
	}
}

func TestFencedLaunchCancellationBeforeGrantHasNoAgentEffect(t *testing.T) {
	dir, permit := fencedAttempt(t)
	marker := filepath.Join(t.TempDir(), "started")
	agent := helperCommand("mark-start")
	agent.Env = append(agent.Env, startMarkerEnv+"="+marker)
	entered, release := make(chan struct{}), make(chan struct{})
	beforeLaunchAuthorization = func() { close(entered); <-release }
	defer func() { beforeLaunchAuthorization = nil }()
	ctx, cancel := context.WithCancel(context.Background())
	type result struct {
		h   *LaunchHandle
		err error
	}
	done := make(chan result, 1)
	go func() {
		h, err := LaunchFenced(ctx, helperCommand("waitability-child-fast"), agent, dir, permit)
		done <- result{h, err}
	}()
	<-entered
	cancel()
	close(release)
	r := <-done
	if r.h == nil || !errors.Is(r.err, ErrLaunchUncertain) {
		t.Fatalf("launch: %v %v", r.h, r.err)
	}
	defer r.h.Close()
	settle, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if _, err := r.h.ResolveStartup(settle); !errors.Is(err, context.Canceled) {
		t.Fatalf("startup: %v", err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("agent side effect: %v", err)
	}
	if decision, err := ownership.Recover(settle, dir); decision != ownership.FencedDecision || err != nil {
		t.Fatalf("recovery: %v %v", decision, err)
	}
}

func TestFencedLaunchCancellationAfterGrantRetainsActionableState(t *testing.T) {
	dir, permit := fencedAttempt(t)
	marker := filepath.Join(t.TempDir(), "started")
	gate := filepath.Join(t.TempDir(), "ready")
	agent := helperCommand("mark-start-wait-exit")
	agent.Env = append(agent.Env, startMarkerEnv+"="+marker)
	launchReadyGatePath = gate
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan fencedLaunchResult, 1)
	var r fencedLaunchResult
	collected := false
	defer func() {
		if err := cleanupFencedLaunchCancellation(cancel, gate, done, &r, collected); err != nil {
			t.Error(err)
		}
		launchReadyGatePath = ""
	}()
	go func() {
		h, err := LaunchFenced(ctx, helperCommand("waitability-child-fast"), agent, dir, permit)
		done <- fencedLaunchResult{h, err}
	}()
	if err := waitForFencedLaunchMarker(marker, done, time.Now().Add(5*time.Second), &r, &collected); err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case r = <-done:
		collected = true
	case <-time.After(5 * time.Second):
		t.Fatal("launch did not return after cancellation")
	}
	if r.h == nil || !errors.Is(r.err, ErrLaunchCommittedPending) {
		t.Fatalf("launch: %v %v", r.h, r.err)
	}
	lock, err := ownership.Acquire(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	record, err := lock.Read()
	_ = lock.Close()
	if err != nil || record.Phase != ownership.RunningPhase || record.AgentPID <= 0 {
		t.Fatalf("actionable evidence: %+v %v", record, err)
	}
	if err := os.WriteFile(gate, []byte("release"), 0o600); err != nil {
		t.Fatal(err)
	} //nolint:gosec // test-owned gate
	settle, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if id, err := r.h.ResolveStartup(settle); err != nil || id.PID != record.AgentPID {
		t.Fatalf("startup: %+v %v", id, err)
	}
	if err := r.h.Stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if code, err := r.h.Wait(settle); code != 0 || err != nil {
		t.Fatalf("wait: %d %v", code, err)
	}
}

type fencedLaunchResult struct {
	h   *LaunchHandle
	err error
}

func waitForFencedLaunchMarker(marker string, done <-chan fencedLaunchResult, deadline time.Time, r *fencedLaunchResult, collected *bool) error {
	for {
		if _, err := os.Stat(marker); err == nil {
			return nil
		}
		select {
		case *r = <-done:
			*collected = true
			if r.err != nil {
				return fmt.Errorf("agent did not start: launch returned: %w", r.err)
			}
			return errors.New("agent did not start: unexpected launch success before marker")
		default:
		}
		if time.Now().After(deadline) {
			return errors.New("agent did not start: marker deadline exceeded")
		}
		select {
		case *r = <-done:
			*collected = true
			if r.err != nil {
				return fmt.Errorf("agent did not start: launch returned: %w", r.err)
			}
			return errors.New("agent did not start: unexpected launch success before marker")
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func TestWaitForFencedLaunchMarkerEarlyResult(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"failure", errors.New("spawn failed"), "spawn failed"},
		{"success", nil, "unexpected launch success"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			marker := filepath.Join(t.TempDir(), "absent")
			gate := filepath.Join(t.TempDir(), "ready")
			read, stdin, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = read.Close() }()
			h := &LaunchHandle{Stdin: stdin}
			done := make(chan fencedLaunchResult, 1)
			done <- fencedLaunchResult{h: h, err: tc.err}
			var r fencedLaunchResult
			collected := false
			got := waitForFencedLaunchMarker(marker, done, time.Now().Add(-time.Second), &r, &collected)
			if got == nil || !strings.Contains(got.Error(), tc.want) || !collected || r.h != h || (tc.err != nil && !errors.Is(got, tc.err)) {
				t.Errorf("early result: error=%v collected=%v handle=%v", got, collected, r.h)
			}
			if err := cleanupFencedLaunchCancellation(func() {}, gate, done, &r, collected); err != nil {
				t.Fatal(err)
			}
			if len(done) != 0 {
				t.Fatal("launch result was not collected exactly once")
			}
			if _, err := stdin.Write([]byte("x")); !errors.Is(err, os.ErrClosed) {
				t.Fatalf("stdin remains open: %v", err)
			}
		})
	}
}

func TestWaitForFencedLaunchMarkerDeadline(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "absent")
	done := make(chan fencedLaunchResult)
	var r fencedLaunchResult
	collected := false
	err := waitForFencedLaunchMarker(marker, done, time.Now().Add(-time.Second), &r, &collected)
	if err == nil || !strings.Contains(err.Error(), "marker deadline exceeded") || collected {
		t.Fatalf("deadline: error=%v collected=%v", err, collected)
	}
}

func cleanupFencedLaunchCancellation(cancel context.CancelFunc, gate string, done <-chan fencedLaunchResult, r *fencedLaunchResult, collected bool) error {
	cancel()
	defer func() {
		if r.h != nil {
			r.h.Close()
		}
	}()
	gateErr := os.WriteFile(gate, []byte("release"), 0o600) //nolint:gosec // test-owned gate
	if !collected {
		select {
		case *r = <-done:
		case <-time.After(5 * time.Second):
			return fmt.Errorf("launch did not return during cleanup: %w", context.DeadlineExceeded)
		}
	}
	return gateErr
}

func TestFencedLaunchCancellationCleanupAfterDeadline(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "ready")
	read, stdin, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = read.Close() }()
	h := &LaunchHandle{Stdin: stdin}
	done := make(chan fencedLaunchResult, 1)
	canceled := false
	var r fencedLaunchResult
	err = cleanupFencedLaunchCancellation(func() { canceled = true; done <- fencedLaunchResult{h: h} }, gate, done, &r, false)
	if err != nil || !canceled || r.h != h {
		t.Fatalf("cleanup: canceled=%v result=%v error=%v", canceled, r.h, err)
	}
	if _, err := os.Stat(gate); err != nil {
		t.Fatalf("gate: %v", err)
	}
	if _, err := stdin.Write([]byte("x")); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("stdin remains open: %v", err)
	}
}

func TestFencedLaunchCancellationCleanupAfterUnexpectedResult(t *testing.T) {
	gate := filepath.Join(t.TempDir(), "ready")
	read, stdin, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = read.Close() }()
	h := &LaunchHandle{Stdin: stdin}
	done := make(chan fencedLaunchResult)
	r := fencedLaunchResult{h: h, err: ErrLaunchUncertain}
	canceled := false
	err = cleanupFencedLaunchCancellation(func() { canceled = true }, gate, done, &r, true)
	if err != nil || !canceled || r.h != h {
		t.Fatalf("cleanup: canceled=%v result=%v error=%v", canceled, r.h, err)
	}
	if _, err := os.Stat(gate); err != nil {
		t.Fatalf("gate: %v", err)
	}
	if _, err := stdin.Write([]byte("x")); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("stdin remains open: %v", err)
	}
}

func TestFencedLaunchFastExitDuringGroupLookup(t *testing.T) {
	dir, permit := fencedAttempt(t)
	marker := filepath.Join(t.TempDir(), "started")
	gate := filepath.Join(t.TempDir(), "group-lookup")
	agent := helperCommand("mark-start")
	agent.Env = append(agent.Env, startMarkerEnv+"="+marker)
	launchGroupGatePath = gate
	launchGroupLookupFault = syscall.ESRCH
	defer func() { launchGroupGatePath = ""; launchGroupLookupFault = 0 }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	type result struct {
		h   *LaunchHandle
		err error
	}
	done := make(chan result, 1)
	go func() {
		h, err := LaunchFenced(ctx, helperCommand("waitability-child-fast"), agent, dir, permit)
		done <- result{h, err}
	}()
	deadline := time.Now().Add(5 * time.Second)
	var pid int
	for {
		lock, err := ownership.Acquire(ctx, dir)
		if err != nil {
			t.Fatal(err)
		}
		record, err := lock.Read()
		_ = lock.Close()
		if err == nil && record.Phase == ownership.RunningPhase {
			pid = record.AgentPID
		}
		if pid > 0 {
			zombie, err := isZombie(pid)
			if err != nil {
				t.Fatal(err)
			}
			if zombie {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("agent did not exit before lookup")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := os.WriteFile(gate, []byte("release"), 0o600); err != nil {
		t.Fatal(err)
	} //nolint:gosec // test-owned gate
	r := <-done
	if r.h == nil || r.err != nil {
		t.Fatalf("fast-exit launch: %v %v", r.h, r.err)
	}
	defer r.h.Close()
	if id := r.h.Identity(); id.PID != pid || id.GroupID != pid || id.StartTime == 0 {
		t.Fatalf("identity: %+v", id)
	}
	if code, err := r.h.Wait(ctx); code != 0 || err != nil {
		t.Fatalf("wait: %d %v", code, err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "started" { //nolint:gosec // marker is under this test's TempDir
		t.Fatalf("agent side effect: %q %v", data, err)
	}
}

func TestFencedLaunchUnknownGroupLookupErrorRetainsUncertainty(t *testing.T) {
	dir, permit := fencedAttempt(t)
	marker := filepath.Join(t.TempDir(), "started")
	agent := helperCommand("mark-start")
	agent.Env = append(agent.Env, startMarkerEnv+"="+marker)
	launchGroupLookupFault = syscall.EIO
	defer func() { launchGroupLookupFault = 0 }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h, err := LaunchFenced(ctx, helperCommand("waitability-child-fast"), agent, dir, permit)
	if h == nil || !errors.Is(err, ErrLaunchUncertain) {
		t.Fatalf("lookup failure: %v %v", h, err)
	}
	defer h.Close()
	if h.Identity() != (Identity{}) {
		t.Fatalf("unverified identity: %+v", h.Identity())
	}
	if code, err := h.Wait(ctx); code != 0 || err != nil {
		t.Fatalf("agent was signaled or not waited: %d %v", code, err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "started" { //nolint:gosec // marker is under this test's TempDir
		t.Fatalf("agent side effect: %q %v", data, err)
	}
	lock, err := ownership.Acquire(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	record, err := lock.Read()
	_ = lock.Close()
	if err != nil || record.Phase != ownership.RunningPhase || record.AgentPID != h.PID() {
		t.Fatalf("actionable evidence: %+v %v", record, err)
	}
}

func TestFencedLaunchMissingOrInvalidAuthorizationNeverStartsAgent(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(string) error
	}{
		{"missing", func(dir string) error { return os.Remove(filepath.Join(dir, "ownership.json")) }},
		{"invalid", func(dir string) error { return os.WriteFile(filepath.Join(dir, "ownership.json"), []byte("{"), 0o600) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, permit := fencedAttempt(t)
			marker := filepath.Join(t.TempDir(), "started")
			agent := helperCommand("mark-start")
			agent.Env = append(agent.Env, startMarkerEnv+"="+marker)
			beforeLaunchAuthorization = func() {
				if err := tc.change(dir); err != nil {
					t.Error(err)
				}
			}
			defer func() { beforeLaunchAuthorization = nil }()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			h, err := LaunchFenced(ctx, helperCommand("waitability-child-fast"), agent, dir, permit)
			if h == nil || !errors.Is(err, ErrLaunchUncertain) {
				t.Fatalf("launch: %v %v", h, err)
			}
			defer h.Close()
			if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("agent side effect: %v", err)
			}
			if decision, err := ownership.Recover(ctx, dir); decision != ownership.Reconcile || err == nil {
				t.Fatalf("missing proof: %v %v", decision, err)
			}
		})
	}
}

func TestFencedLaunchLockExcludesSpawn(t *testing.T) {
	dir, permit := fencedAttempt(t)
	marker := filepath.Join(t.TempDir(), "started")
	agent := helperCommand("mark-start")
	agent.Env = append(agent.Env, startMarkerEnv+"="+marker)
	var held *ownership.Lock
	beforeLaunchAuthorization = func() {
		lock, err := ownership.Acquire(context.Background(), dir)
		if err != nil {
			t.Error(err)
			return
		}
		held = lock
	}
	defer func() { beforeLaunchAuthorization = nil }()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	h, err := LaunchFenced(ctx, helperCommand("waitability-child-fast"), agent, dir, permit)
	if held == nil {
		t.Fatal("test did not acquire ownership lock")
	}
	defer func() {
		if held != nil {
			_ = held.Close()
		}
	}()
	if h == nil || !errors.Is(err, ErrLaunchUncertain) {
		t.Fatalf("launch while lock held: %v %v", h, err)
	}
	defer h.Close()
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("spawn crossed locked boundary: %v", err)
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	held = nil
	if decision, err := ownership.Recover(ctx, dir); decision != ownership.FencedDecision || err != nil {
		t.Fatalf("unlaunched reservation: %v %v", decision, err)
	}
}

func TestFencedLaunchLockDoesNotLeakToAgent(t *testing.T) {
	dir, permit := fencedAttempt(t)
	marker := filepath.Join(t.TempDir(), "started")
	agent := helperCommand("mark-start-sleep")
	agent.Env = append(agent.Env, startMarkerEnv+"="+marker)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h, err := LaunchFenced(ctx, helperCommand("waitability-child-fast"), agent, dir, permit)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	ready := make([]byte, len("ready\n"))
	if _, err := io.ReadFull(h.Stdout, ready); err != nil || string(ready) != "ready\n" {
		t.Fatalf("agent readiness: %q %v", ready, err)
	}
	if data, err := os.ReadFile(marker); err != nil || string(data) != "started" { //nolint:gosec // marker is under this test's TempDir
		t.Fatalf("agent marker: %q %v", data, err)
	}
	lock, err := ownership.Acquire(ctx, dir)
	if err != nil {
		t.Fatalf("lock retained by child: %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if outcome := h.Run(ctx, closedControl()); outcome.CleanupErr != nil {
		t.Fatalf("cleanup: %+v", outcome)
	}
}

func closedControl() <-chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

// TestFencedLaunchRecordsCompleteOnlyAfterVerifiedEmptyGroup is this
// package's own durable half of "verified cleanup before replay": a
// restart has no in-memory LifecycleOutcome to read, only whatever this
// attempt's own ownership record says. Before this, nothing in
// production ever wrote the record's Complete phase at all -- a
// restart's ownership.Recover had no way to ever see anything but
// Reserved, Launching or Running for an attempt that actually finished
// cleanly. This proves Complete is now durably recorded, with the
// actual agent PID that exited, once -- and only once -- the group is
// independently confirmed empty, not merely claimed.
func TestFencedLaunchRecordsCompleteOnlyAfterVerifiedEmptyGroup(t *testing.T) {
	dir, permit := fencedAttempt(t)
	marker := filepath.Join(t.TempDir(), "started")
	agent := helperCommand("mark-start")
	agent.Env = append(agent.Env, startMarkerEnv+"="+marker)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h, err := LaunchFenced(ctx, helperCommand("waitability-child-fast"), agent, dir, permit)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	pid := h.PID()
	if _, err := h.ResolveStartup(ctx); err != nil {
		t.Fatalf("ResolveStartup: %v", err)
	}
	if outcome := h.Run(ctx, nil); outcome.CleanupErr != nil {
		t.Fatalf("cleanup: %+v", outcome)
	}
	lock, err := ownership.Acquire(ctx, dir)
	if err != nil {
		t.Fatalf("Acquire after completion: %v", err)
	}
	defer func() { _ = lock.Close() }()
	record, err := lock.Read()
	if err != nil {
		t.Fatalf("Read after completion: %v", err)
	}
	if record.Phase != ownership.Complete || record.AgentPID != pid {
		t.Fatalf("record = %+v, want phase %q and agent pid %d", record, ownership.Complete, pid)
	}
}
