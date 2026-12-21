//go:build darwin

package procs

import (
	"context"
	"errors"
	"os/exec"
	"syscall"
	"testing"
)

func reapedChild(t *testing.T) Identity {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	pid := cmd.Process.Pid
	if err := cmd.Wait(); err != nil {
		t.Fatalf("wait child: %v", err)
	}
	return Identity{PID: pid, GroupID: pid}
}

func liveChild(t *testing.T) Identity {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", "exec sleep 30")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start live child: %v", err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		if err := cmd.Wait(); err != nil && !errors.Is(err, syscall.ECHILD) {
			// A killed process normally returns an ExitError.
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Errorf("wait live child: %v", err)
			}
		}
	})
	id, err := DefaultLookup(cmd.Process.Pid)
	if err != nil {
		t.Fatalf("lookup live child: %v", err)
	}
	return id
}

func TestDefaultLookup_ReapedChild(t *testing.T) {
	id := reapedChild(t)
	if _, err := DefaultLookup(id.PID); !errors.Is(err, ErrProcessNotFound) {
		t.Fatalf("DefaultLookup(%d) error = %v, want ErrProcessNotFound", id.PID, err)
	}
}

func TestFindStale_SkipsReapedChild(t *testing.T) {
	reaped := reapedChild(t)
	live := liveChild(t)
	got, err := FindStale([]Identity{reaped, live}, DefaultLookup)
	if err != nil {
		t.Fatalf("FindStale: %v", err)
	}
	if len(got) != 1 || got[0] != live {
		t.Fatalf("FindStale = %+v, want only %+v", got, live)
	}
}

func TestStopIdentity_ReapedChildDoesNotSignal(t *testing.T) {
	reaped := reapedChild(t)
	live := liveChild(t)
	if err := StopIdentity(context.Background(), reaped, StopOptions{}); !errors.Is(err, ErrStaleIdentity) {
		t.Fatalf("StopIdentity error = %v, want ErrStaleIdentity", err)
	}
	if err := syscall.Kill(live.PID, 0); err != nil {
		t.Fatalf("live child %d received a signal: %v", live.PID, err)
	}
}
