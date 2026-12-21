//go:build linux || darwin

package procs

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestObserveChildExit(t *testing.T) {
	cmd := exec.Command("sleep", "0.05")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	start, err := readStartTime(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if exited, err := ObserveChildExit(ctx, cmd.Process.Pid, start+1); exited || err == nil {
		t.Fatalf("changed child identity became proof: %v, %v", exited, err)
	}
	exited, err := ObserveChildExit(ctx, cmd.Process.Pid, start)
	if err != nil || !exited {
		t.Fatalf("exit: %v, %v", exited, err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("observer reaped child: %v", err)
	}
}

func TestObserveAlreadyExitedChild(t *testing.T) {
	cmd := exec.Command("true")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	start, err := readStartTime(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	// Leave the child waitable while registering the observer.
	time.Sleep(20 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if exited, err := ObserveChildExit(ctx, cmd.Process.Pid, start+1); exited || err == nil {
		t.Fatalf("changed exited child became proof: %v, %v", exited, err)
	}
	exited, err := ObserveChildExit(ctx, cmd.Process.Pid, start)
	if err != nil || !exited {
		t.Fatalf("fast exit: %v, %v", exited, err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("observer reaped child: %v", err)
	}
}

func TestObserveChildExitUncertain(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if exited, err := ObserveChildExit(ctx, 99999999, 1); exited || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled observation: %v, %v", exited, err)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if exited, err := ObserveChildExit(ctx, 99999999, 1); exited || err == nil {
		t.Fatalf("unrelated PID became proof: %v, %v", exited, err)
	}
	start, err := readStartTime(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if exited, err := ObserveChildExit(ctx, os.Getpid(), start); exited || err == nil {
		t.Fatalf("non-child became proof: %v, %v", exited, err)
	}
}
