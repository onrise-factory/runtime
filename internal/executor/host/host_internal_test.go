package host

import "testing"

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
