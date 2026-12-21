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

func TestObserveChildExitAfterWait(t *testing.T) {
	cmd := helperCommand("waitability-child-delay")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	defer func() {
		if !waited {
			_ = cmd.Wait()
		}
	}()
	start, err := readStartTime(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if exited, err := ObserveChildExit(ctx, cmd.Process.Pid, start); err != nil || !exited {
		t.Fatalf("before Wait: exited=%v, err=%v", exited, err)
	}
	waitErr := cmd.Wait()
	waited = true
	if waitErr != nil {
		t.Fatalf("Wait after observation: %v", waitErr)
	}
	afterCtx, afterCancel := context.WithTimeout(context.Background(), time.Second)
	defer afterCancel()
	if exited, err := ObserveChildExit(afterCtx, cmd.Process.Pid, start); exited || err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("reaped child reported owned: exited=%v, err=%v", exited, err)
	}
}

func TestCanceledObserveLeavesWaitUsable(t *testing.T) {
	cmd := helperCommand("waitability-child-delay")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	start, err := readStartTime(cmd.Process.Pid)
	if err != nil {
		_ = cmd.Wait()
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	exited, observeErr := ObserveChildExit(ctx, cmd.Process.Pid, start)
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	select {
	case waitErr := <-waited:
		if exited || !errors.Is(observeErr, context.DeadlineExceeded) || waitErr != nil {
			t.Fatalf("canceled observation: exited=%v, err=%v, Wait=%v", exited, observeErr, waitErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Wait did not finish after canceled observation")
	}
}
