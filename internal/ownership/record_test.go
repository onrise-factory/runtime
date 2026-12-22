package ownership

import (
	"context"
	"errors"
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
	r.AgentStart = 321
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
