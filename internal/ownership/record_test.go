package ownership

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAttemptTransitions(t *testing.T) {
	dir := t.TempDir()
	dir = filepath.Join(dir, "a")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	lock, err := Acquire(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	r := Record{Attempt: "a", Generation: 2, Nonce: "random", HelperPID: 123, HelperStart: 456}
	if err := lock.Begin(r); err != nil {
		t.Fatal(err)
	}
	if err := lock.Complete(r); !errors.Is(err, ErrTransition) {
		t.Fatalf("premature completion: %v", err)
	}
	r.AgentPID = 789
	if err := lock.Running(r); err != nil {
		t.Fatal(err)
	}
	wrong := r
	wrong.Nonce = "other"
	if err := lock.Complete(wrong); !errors.Is(err, ErrTransition) {
		t.Fatalf("foreign completion: %v", err)
	}
	if err := lock.Complete(r); err != nil {
		t.Fatal(err)
	}
	read, err := lock.Read()
	if err != nil || read.Phase != Complete || read.Nonce != r.Nonce {
		t.Fatalf("readback: %+v, %v", read, err)
	}
	if err := lock.Begin(r); !errors.Is(err, ErrTransition) {
		t.Fatalf("overwrite completed record: %v", err)
	}
	foreign := r
	foreign.Generation++
	if err := lock.Complete(foreign); !errors.Is(err, ErrTransition) {
		t.Fatalf("foreign generation: %v", err)
	}
	info, err := os.Stat(filepath.Join(dir, "ownership.json"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("record mode: %v, %v", info, err)
	}
}

// TestRecord_FencedNegativeAgentPIDRejected proves a Fenced record
// carrying a negative AgentPID -- never a legitimate never-launched (0)
// or proven-drained (positive) shape -- is never treated as valid
// evidence.
func TestRecord_FencedNegativeAgentPIDRejected(t *testing.T) {
	dir := attemptDir(t)
	if err := os.WriteFile(filepath.Join(dir, recordName), []byte(`{"attempt":"a","generation":7,"nonce":"n","helper_pid":1,"helper_start":1,"agent_pid":-1,"phase":"fenced"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	decision, err := Recover(context.Background(), dir)
	if decision != Reconcile || !errors.Is(err, ErrReconciliationRequired) {
		t.Fatalf("negative AgentPID fenced record accepted: %v %v", decision, err)
	}
}

// TestRecord_FencedLegitimateAgentPIDsPreserved proves the two
// legitimate Fenced shapes -- never launched (0) and proven-drained
// (positive) -- both still read back successfully.
func TestRecord_FencedLegitimateAgentPIDsPreserved(t *testing.T) {
	for _, pid := range []int{0, 999} {
		t.Run(fmt.Sprintf("pid=%d", pid), func(t *testing.T) {
			dir := attemptDir(t)
			r := Record{Attempt: "a", Generation: 1, Nonce: "n", HelperPID: 1, HelperStart: 1, AgentPID: pid, Phase: Fenced}
			lock, err := Acquire(context.Background(), dir)
			if err != nil {
				t.Fatal(err)
			}
			if err := lock.write(r); err != nil {
				t.Fatal(err)
			}
			read, err := lock.Read()
			_ = lock.Close()
			if err != nil || read != r {
				t.Fatalf("legitimate fenced record rejected: %+v %v", read, err)
			}
		})
	}
}

func TestAttemptLockContention(t *testing.T) {
	dir := t.TempDir()
	dir = filepath.Join(dir, "a")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	first, err := Acquire(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if second, err := Acquire(ctx, dir); second != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("contender: %v, %v", second, err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	third, err := Acquire(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = third.Close() }()
	if _, err := os.Stat(filepath.Join(dir, "ownership.lock")); err != nil {
		t.Fatalf("lock unlinked: %v", err)
	}
	if err := third.Close(); err != nil {
		t.Fatal(err)
	}
	if err := third.Begin(Record{Attempt: "a", Generation: 1, Nonce: "n", HelperPID: 1, HelperStart: 1}); err == nil {
		t.Fatal("closed lock permitted a write")
	}
}

// TestAcquireReadOnly_NeverCreatesTheLockFile: a missing lock, with or
// without a surviving record file, must fail open, not be created.
func TestAcquireReadOnly_NeverCreatesTheLockFile(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "empty")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireReadOnly(context.Background(), dir); err == nil {
		t.Fatal("want an open error for a missing lock file")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("AcquireReadOnly created something: entries=%v err=%v", entries, err)
	}

	lock, err := Acquire(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	r := Record{Attempt: "empty", Generation: 1, Nonce: "n", HelperPID: 1, HelperStart: 1}
	if err := lock.Begin(r); err != nil {
		t.Fatal(err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if ro, err := AcquireReadOnly(context.Background(), dir); err != nil {
		t.Fatalf("AcquireReadOnly on a real lock: %v", err)
	} else if err := ro.Close(); err != nil {
		t.Fatal(err)
	}

	// Partial restore: the record survives, but its lock does not.
	if err := os.Remove(filepath.Join(dir, lockName)); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireReadOnly(context.Background(), dir); err == nil {
		t.Fatal("want an open error: the record survived but the lock file did not")
	}
	if _, err := os.Stat(filepath.Join(dir, lockName)); !os.IsNotExist(err) {
		t.Fatalf("AcquireReadOnly recreated the missing lock file: %v", err)
	}
}
