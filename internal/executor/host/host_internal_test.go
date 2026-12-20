package host

import (
	"testing"
	"time"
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
