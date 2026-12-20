package host

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
)

// TestRun_MaxTokensPerStepDefaultsAndFloors covers AC4: zero or any
// negative value leaves the 2,000,000-token default in place rather
// than disabling the watchdog. White-box (same package) since it
// inspects the unexported field directly, with no process run needed.
func TestRun_MaxTokensPerStepDefaultsAndFloors(t *testing.T) {
	if got := New(nil, WithMaxTokensPerStep(0)).maxTokensPerStep; got != defaultMaxTokensPerStep {
		t.Errorf("maxTokensPerStep with WithMaxTokensPerStep(0) = %d, want default %d", got, defaultMaxTokensPerStep)
	}
	if got := New(nil, WithMaxTokensPerStep(-5)).maxTokensPerStep; got != defaultMaxTokensPerStep {
		t.Errorf("maxTokensPerStep with WithMaxTokensPerStep(-5) = %d, want default %d", got, defaultMaxTokensPerStep)
	}
	const want int64 = 123
	if got := New(nil, WithMaxTokensPerStep(want)).maxTokensPerStep; got != want {
		t.Errorf("maxTokensPerStep with WithMaxTokensPerStep(%d) = %d, want %d", want, got, want)
	}
}

// TestRun_IdleTimeoutDefaultsAndFloors covers AC5's default: zero or any
// negative duration leaves the 10-minute default in place rather than
// disabling the watchdog.
func TestRun_IdleTimeoutDefaultsAndFloors(t *testing.T) {
	if got := New(nil, WithIdleTimeout(0)).idleTimeout; got != defaultIdleTimeout {
		t.Errorf("idleTimeout with WithIdleTimeout(0) = %s, want default %s", got, defaultIdleTimeout)
	}
	if got := New(nil, WithIdleTimeout(-1)).idleTimeout; got != defaultIdleTimeout {
		t.Errorf("idleTimeout with WithIdleTimeout(-1) = %s, want default %s", got, defaultIdleTimeout)
	}
	const want = 30 * time.Millisecond
	if got := New(nil, WithIdleTimeout(want)).idleTimeout; got != want {
		t.Errorf("idleTimeout with WithIdleTimeout(%s) = %s, want %s", want, got, want)
	}
}

// noopBlobStore discards every Put and reports every Get as not found,
// enough for a test that only cares about Run's returned StepResult.
type noopBlobStore struct{}

func (noopBlobStore) Put(_ context.Context, _ string, data io.Reader) error {
	_, err := io.Copy(io.Discard, data)
	return err
}

func (noopBlobStore) Get(_ context.Context, _ string) (io.ReadCloser, error) {
	return nil, errors.New("noopBlobStore: not found")
}

func (noopBlobStore) Exists(_ context.Context, _ string) (bool, error) {
	return false, nil
}

// TestRun_IdleDoesNotTripOnDelayedExitHandling covers the bug where
// onProcessExited treated idle.stop()'s return value as proof that the
// idle deadline had elapsed before the process exited, when it only
// proved the timer had already fired by the time onProcessExited got
// around to calling stop -- which Run's own goroutine can be delayed in
// doing for reasons that have nothing to do with the process's actual
// lifetime (GC pause, scheduler contention, a slow branch earlier in
// onProcessExited). testHookOnProcessExited makes that delay
// deterministic: the fake claude exits almost immediately after writing
// one result line, well inside the idle window, but onProcessExited's
// own handling of that exit is held up past the idle deadline before it
// ever looks at idle. The real exit time was recorded independently (in
// the goroutine that actually observed Wait returning), strictly before
// idle's own independently-recorded fire time, so the step must still
// report success.
func TestRun_IdleDoesNotTripOnDelayedExitHandling(t *testing.T) {
	scriptPath := filepath.Join(t.TempDir(), "claude")
	script := "#!/bin/sh\necho '{\"type\":\"result\",\"is_error\":false,\"result\":\"done\",\"session_id\":\"sess-delayed-exit\"}'\n"
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil { //nolint:gosec // test-only fake CLI script, not an artifact served to users
		t.Fatalf("write fake claude script: %v", err)
	}

	const idleTimeout = 20 * time.Millisecond

	prevHook := testHookOnProcessExited.Load()
	hook := func() { time.Sleep(5 * idleTimeout) }
	testHookOnProcessExited.Store(&hook)
	defer testHookOnProcessExited.Store(prevHook)

	executor := New(noopBlobStore{},
		WithClaudePath(scriptPath),
		WithIdleTimeout(idleTimeout),
		WithEnv(os.Environ()),
	)

	result, err := executor.Run(context.Background(), core.StepInput{
		WorkDir:   t.TempDir(),
		Prompt:    "go",
		RunID:     "run-delayed-exit",
		StepID:    "step-delayed-exit",
		AttemptID: "attempt-delayed-exit",
	})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if result.Status != core.StepSucceeded {
		t.Fatalf("Status = %q, want %q (idle must not trip just because Run's own goroutine was slow to notice an already-completed exit)", result.Status, core.StepSucceeded)
	}
}

// TestIdleTripped_IsPureFunctionOfTimestamps is a pure unit test of the
// idle verdict: idleTripped must depend only on the gap between
// lastLine and the moment being judged, never on any timer or goroutine
// -- it takes no lock and starts nothing, so this test constructs no
// idleWatchdog and starts no real timer, and so cannot race any other
// test's leftover AfterFunc callback.
func TestIdleTripped_IsPureFunctionOfTimestamps(t *testing.T) {
	const timeout = 100 * time.Millisecond
	start := time.Now()

	cases := []struct {
		name        string
		gap         time.Duration
		wantTripped bool
	}{
		{"gap_below_timeout", 60 * time.Millisecond, false},
		{"gap_at_timeout", timeout, true},
		{"gap_above_timeout", 150 * time.Millisecond, true},
		{"checked_just_before_deadline", timeout - time.Millisecond, false},
		{"checked_just_after_deadline", timeout + time.Millisecond, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			checkAt := start.Add(tc.gap)
			if got := idleTripped(start, checkAt, timeout); got != tc.wantTripped {
				t.Errorf("idleTripped(lastLine+%s) = %v, want %v", tc.gap, got, tc.wantTripped)
			}
		})
	}
}

// TestRun_IdleTripsWhenWakeNotificationIsDelayedPastExit covers the
// mirror image of the delayed-exit-handling bug: idle's wake-up
// notification is delayed (via testHookIdleWake) until well after the
// fake claude process -- which produces no stdout line at all and so
// never resets idle past process start -- has already exited on its
// own. The genuine idle deadline elapsed strictly before the process
// exited, so the exit path must still report idle_timeout, regardless
// of how late the wake-up notification telling Run about it arrives (or
// whether it arrives before Run has already moved on).
func TestRun_IdleTripsWhenWakeNotificationIsDelayedPastExit(t *testing.T) {
	scriptPath := filepath.Join(t.TempDir(), "claude")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"--version\" ]; then echo fake-1.0; exit 0; fi\n" +
		"sleep 0.04\n"
	if err := os.WriteFile(scriptPath, []byte(script), 0o700); err != nil { //nolint:gosec // test-only fake CLI script, not an artifact served to users
		t.Fatalf("write fake claude script: %v", err)
	}

	const idleTimeout = 15 * time.Millisecond

	prevHook := testHookIdleWake.Load()
	hook := func() { time.Sleep(80 * time.Millisecond) }
	testHookIdleWake.Store(&hook)
	defer testHookIdleWake.Store(prevHook)

	executor := New(noopBlobStore{},
		WithClaudePath(scriptPath),
		WithIdleTimeout(idleTimeout),
		WithEnv(os.Environ()),
	)

	result, err := executor.Run(context.Background(), core.StepInput{
		WorkDir:   t.TempDir(),
		Prompt:    "go",
		RunID:     "run-idle-wake-delayed",
		StepID:    "step-idle-wake-delayed",
		AttemptID: "attempt-idle-wake-delayed",
	})
	if err != nil {
		t.Fatalf("Run() error = %v, want nil", err)
	}
	if result.Status != core.StepIdleTimeout {
		t.Fatalf("Status = %q, want %q (the idle deadline genuinely elapsed while the process was still alive, even though the wake-up notification telling Run about it was delayed past the process's own exit)", result.Status, core.StepIdleTimeout)
	}
}
