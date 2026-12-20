package ledger_test

import (
	"errors"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/ledger"
)

// baseValidInput returns an Input that Build accepts, for tests that
// mutate one typed field to make it genuinely invalid.
func baseValidInput() ledger.Input {
	return ledger.Input{
		Run:     ledger.RunInput{ID: "run-1", StartedAt: time.Unix(0, 0).UTC(), EndedAt: time.Unix(300, 0).UTC()},
		Factory: ledger.FactoryInput{Name: "factory", CSFSVersion: "0.1"},
		Agent:   ledger.AgentInput{Name: "implement", Role: "implement", Model: "model-x"},
		Stage:   "implement",
		Approvals: []ledger.ApprovalInput{{
			Name: "diff-review",
			Kind: "diff",
			Approvers: []ledger.ApproverInput{
				{ID: "1", Decision: "approved", DecidedAt: time.Unix(100, 0).UTC()},
			},
		}},
		Checks: []ledger.CheckInput{{
			Name:    "test",
			Command: "go test ./...",
			Attempts: []ledger.CheckAttemptInput{
				{Number: 1, ExitCode: 0, DurationSeconds: 1, Passed: true},
			},
		}},
		Cost: ledger.CostInput{InputTokens: 10, OutputTokens: 5, Retries: 0},
		ChangeRefs: ledger.ChangeRefsInput{
			Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			Owner:  "acme",
			Name:   "widget",
		},
	}
}

func TestBuild_RejectsInvalidTypedInput(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*ledger.Input)
		pointer string
	}{
		{
			// Lowercased, this still fails the subject digest's
			// lowercase-only gitCommit pattern.
			name:    "non-hex commit",
			mutate:  func(in *ledger.Input) { in.ChangeRefs.Commit = "zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz" },
			pointer: "/subject/0/digest/gitCommit",
		},
		{
			name:    "short commit",
			mutate:  func(in *ledger.Input) { in.ChangeRefs.Commit = "abc123" },
			pointer: "/subject/0/digest/gitCommit",
		},
		{
			name:    "empty required string",
			mutate:  func(in *ledger.Input) { in.Stage = "" },
			pointer: "/predicate/stage",
		},
		{
			name:    "decision outside enum",
			mutate:  func(in *ledger.Input) { in.Approvals[0].Approvers[0].Decision = "maybe" },
			pointer: "/predicate/approvals/0/approvers/0/decision",
		},
		{
			name:    "negative token count",
			mutate:  func(in *ledger.Input) { in.Cost.InputTokens = -1 },
			pointer: "/predicate/cost/inputTokens",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := baseValidInput()
			tc.mutate(&in)

			_, err := ledger.Build(in)
			if err == nil {
				t.Fatalf("Build: want error, got nil")
			}
			var ve *ledger.ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("Build: want *ValidationError, got %T: %v", err, err)
			}
			if ve.Pointer != tc.pointer {
				t.Errorf("Pointer = %q, want %q", ve.Pointer, tc.pointer)
			}
		})
	}
}

func TestBuild_RejectsDuplicateCheckName(t *testing.T) {
	in := baseValidInput()
	in.Checks = append(in.Checks, ledger.CheckInput{
		Name:    "test",
		Command: "go test ./... -race",
		Attempts: []ledger.CheckAttemptInput{
			{Number: 1, ExitCode: 0, DurationSeconds: 1, Passed: true},
		},
	})

	_, err := ledger.Build(in)
	if err == nil {
		t.Fatalf("Build: want error, got nil")
	}
	var ve *ledger.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("Build: want *ValidationError, got %T: %v", err, err)
	}
	if ve.Pointer != "/predicate/checks" {
		t.Errorf("Pointer = %q, want /predicate/checks", ve.Pointer)
	}
}
