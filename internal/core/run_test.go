package core

import (
	"errors"
	"testing"
)

func TestRunStates_MatchSharedDefinitions(t *testing.T) {
	want := map[RunState]bool{
		RunState("queued"):           true,
		RunState("running"):          true,
		RunState("waiting_approval"): true,
		RunState("blocked"):          true,
		RunState("needs_reconcile"):  true,
		RunState("succeeded"):        true,
		RunState("failed"):           true,
		RunState("cancelled"):        true,
	}

	got := RunStates()
	if len(got) != len(want) {
		t.Fatalf("RunStates() returned %d states, want %d: %v", len(got), len(want), got)
	}

	seen := make(map[RunState]bool, len(got))
	for _, s := range got {
		if seen[s] {
			t.Fatalf("RunStates() returned duplicate state %q", s)
		}
		seen[s] = true
		if !want[s] {
			t.Fatalf("RunStates() returned unexpected state %q", s)
		}
	}
	for s := range want {
		if !seen[s] {
			t.Fatalf("RunStates() is missing state %q", s)
		}
	}
}

func TestCanTransition_AllPairs(t *testing.T) {
	allowed := map[RunState]map[RunState]bool{
		RunQueued: {
			RunRunning:   true,
			RunCancelled: true,
		},
		RunRunning: {
			RunWaitingApproval: true,
			RunBlocked:         true,
			RunNeedsReconcile:  true,
			RunSucceeded:       true,
			RunFailed:          true,
			RunCancelled:       true,
		},
		RunWaitingApproval: {
			RunRunning:   true,
			RunBlocked:   true,
			RunCancelled: true,
		},
		RunNeedsReconcile: {
			RunRunning:   true,
			RunCancelled: true,
		},
		RunBlocked: {
			RunCancelled: true,
		},
	}

	states := RunStates()
	wantAllowedCount := 0
	for from, tos := range allowed {
		_ = from
		wantAllowedCount += len(tos)
	}
	if wantAllowedCount != 14 {
		t.Fatalf("test fixture has %d allowed pairs, want 14", wantAllowedCount)
	}

	gotAllowedCount := 0
	for _, from := range states {
		for _, to := range states {
			want := allowed[from][to]
			got := CanTransition(from, to)
			if got != want {
				t.Errorf("CanTransition(%q, %q) = %v, want %v", from, to, got, want)
			}
			if want {
				gotAllowedCount++
			}

			result, err := Transition(from, to)
			if want {
				if err != nil {
					t.Errorf("Transition(%q, %q) returned unexpected error %v", from, to, err)
				}
				if result != to {
					t.Errorf("Transition(%q, %q) = %q, want %q", from, to, result, to)
				}
				continue
			}

			if err == nil {
				t.Errorf("Transition(%q, %q) returned no error, want *InvalidTransitionError", from, to)
				continue
			}
			var invalidErr *InvalidTransitionError
			if !errors.As(err, &invalidErr) {
				t.Errorf("Transition(%q, %q) returned %T, want *InvalidTransitionError", from, to, err)
				continue
			}
			if invalidErr.From != from || invalidErr.To != to {
				t.Errorf("Transition(%q, %q) error names (%q, %q), want (%q, %q)", from, to, invalidErr.From, invalidErr.To, from, to)
			}
		}
	}

	if gotAllowedCount != 14 {
		t.Fatalf("CanTransition reported %d allowed pairs across the state space, want 14", gotAllowedCount)
	}
}
