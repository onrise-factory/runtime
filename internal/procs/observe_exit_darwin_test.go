package procs

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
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
		name     string
		deadline bool
		want     error
	}{
		{"cancel", false, context.Canceled},
		{"deadline", true, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var ctx context.Context
				var cancel context.CancelFunc
				if tc.deadline {
					ctx, cancel = context.WithTimeout(context.Background(), 25*time.Millisecond)
				} else {
					ctx, cancel = context.WithCancel(context.Background())
				}
				defer cancel()
				entered := make(chan struct{})
				if !tc.deadline {
					go func() {
						<-entered
						select {
						case <-time.After(25 * time.Millisecond):
							cancel()
						case <-ctx.Done():
						}
					}()
				}
				waits := 0
				noBackoff := errors.New("repeated immediate event without backoff")
				wait := func() (unix.Kevent_t, bool, error) {
					waits++
					if waits == 1 {
						close(entered)
					}
					if waits > 3 {
						cancel()
						return unix.Kevent_t{}, false, noBackoff
					}
					return noteExit, true, nil
				}
				start := time.Now()
				exited, err := observeChildExitEvents(ctx, func() (bool, error) { return false, nil }, func() (unix.Kevent_t, bool, error) { return noteExit, true, nil }, wait)
				if exited || !errors.Is(err, tc.want) || waits != 3 || time.Since(start) != 25*time.Millisecond {
					t.Fatalf("exited=%v err=%v waits=%d elapsed=%v", exited, err, waits, time.Since(start))
				}
			})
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
