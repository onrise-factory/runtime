package procs

import (
	"context"
	"errors"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestObserveChildExitEventsRetriesUnconfirmedExit(t *testing.T) {
	noteExit := unix.Kevent_t{Filter: unix.EVFILT_PROC, Fflags: unix.NOTE_EXIT}
	esrch := unix.Kevent_t{Flags: unix.EV_ERROR, Data: int64(unix.ESRCH)}
	for _, tc := range []struct {
		name     string
		register unix.Kevent_t
		regEvent bool
		wait     unix.Kevent_t
	}{
		{"registration note", noteExit, true, noteExit},
		{"registration ESRCH", esrch, true, noteExit},
		{"wait note", unix.Kevent_t{}, false, noteExit},
		{"wait ESRCH", unix.Kevent_t{}, false, esrch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checks, waits := 0, 0
			state := func() (bool, error) {
				checks++
				return checks == 2, nil
			}
			register := func() (unix.Kevent_t, bool, error) { return tc.register, tc.regEvent, nil }
			wait := func() (unix.Kevent_t, bool, error) {
				waits++
				return tc.wait, true, nil
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			exited, err := observeChildExitEvents(ctx, state, register, wait)
			wantWaits := 2
			if tc.regEvent {
				wantWaits = 1
			}
			if err != nil || !exited || checks != 2 || waits != wantWaits {
				t.Fatalf("exited=%v err=%v checks=%d waits=%d", exited, err, checks, waits)
			}
		})
	}
}

func TestObserveChildExitEventsTerminationAndErrors(t *testing.T) {
	noteExit := unix.Kevent_t{Filter: unix.EVFILT_PROC, Fflags: unix.NOTE_EXIT}
	for _, tc := range []struct {
		name string
		ctx  func() (context.Context, context.CancelFunc)
		want error
	}{
		{"cancel", func() (context.Context, context.CancelFunc) { return context.WithCancel(context.Background()) }, context.Canceled},
		{"deadline", func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), time.Millisecond)
		}, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := tc.ctx()
			defer cancel()
			waits := 0
			wait := func() (unix.Kevent_t, bool, error) {
				waits++
				select {
				case <-ctx.Done():
					return unix.Kevent_t{}, false, nil
				case <-time.After(time.Millisecond):
					return noteExit, true, nil
				}
			}
			if tc.name == "cancel" {
				go func() { <-time.After(time.Millisecond); cancel() }()
			}
			exited, err := observeChildExitEvents(ctx, func() (bool, error) { return false, nil }, func() (unix.Kevent_t, bool, error) { return noteExit, true, nil }, wait)
			if exited || !errors.Is(err, tc.want) || waits > 10 {
				t.Fatalf("exited=%v err=%v waits=%d", exited, err, waits)
			}
		})
	}
	identityErr := unix.ECHILD
	for _, tc := range []struct {
		name  string
		state func() (bool, error)
		reg   unix.Kevent_t
		want  error
	}{
		{"identity", func() (bool, error) { return false, identityErr }, noteExit, identityErr},
		{"lookup", func() (bool, error) { return false, unix.ESRCH }, noteExit, unix.ESRCH},
		{"invalid event", func() (bool, error) { return false, nil }, unix.Kevent_t{Filter: unix.EVFILT_PROC}, unix.EINVAL},
		{"event error", func() (bool, error) { return false, nil }, unix.Kevent_t{Flags: unix.EV_ERROR, Data: int64(unix.EPERM)}, unix.EIO},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exited, err := observeChildExitEvents(context.Background(), tc.state, func() (unix.Kevent_t, bool, error) { return tc.reg, true, nil }, func() (unix.Kevent_t, bool, error) { t.Fatal("unexpected wait"); return unix.Kevent_t{}, false, nil })
			if exited || !errors.Is(err, tc.want) {
				t.Fatalf("exited=%v err=%v", exited, err)
			}
		})
	}
}
