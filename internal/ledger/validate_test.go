package ledger_test

import (
	"encoding/json"
	"errors"
	"math"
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
			// Invalid in both the subject digest (lowercased from this
			// same value) and changeRefs.commit; deepestCause's
			// lexicographic tie-break always picks
			// "/predicate/changeRefs/commit" over
			// "/subject/0/digest/gitCommit".
			name:    "non-hex commit",
			mutate:  func(in *ledger.Input) { in.ChangeRefs.Commit = "zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz" },
			pointer: "/predicate/changeRefs/commit",
		},
		{
			name:    "short commit",
			mutate:  func(in *ledger.Input) { in.ChangeRefs.Commit = "abc123" },
			pointer: "/predicate/changeRefs/commit",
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
		{
			name: "NaN usdEstimate",
			mutate: func(in *ledger.Input) {
				nan := math.NaN()
				in.Cost.USDEstimate = &nan
			},
			pointer: "/predicate/cost/usdEstimate",
		},
		{
			name: "+Inf scenario satisfaction",
			mutate: func(in *ledger.Input) {
				in.Scenarios = &ledger.ScenariosInput{Suite: "acceptance-holdout", Satisfaction: math.Inf(1)}
			},
			pointer: "/predicate/scenarios/satisfaction",
		},
		{
			name:    "NaN check duration",
			mutate:  func(in *ledger.Input) { in.Checks[0].Attempts[0].DurationSeconds = math.NaN() },
			pointer: "/predicate/checks/0/attempts/0/durationSeconds",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Run several times: deepestCause's tie-break must be
			// stable even though jsonschema/v6 does not order Causes
			// deterministically across runs.
			for i := 0; i < 20; i++ {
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
					t.Fatalf("Pointer = %q, want %q", ve.Pointer, tc.pointer)
				}
			}
		})
	}
}

// TestValidateStatementJSON_RejectsMissingRequiredField proves the
// exported ValidateStatementJSON (in-scope item 3) rejects exactly what
// the package's own unexported schema validation already rejects: it
// marshals a valid Statement, deletes one required key from its decoded
// JSON tree, and calls the exported entry point directly, without going
// through Build.
func TestValidateStatementJSON_RejectsMissingRequiredField(t *testing.T) {
	stmt, err := ledger.Build(baseValidInput())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	data, err := json.Marshal(stmt)
	if err != nil {
		t.Fatalf("marshal statement: %v", err)
	}
	var tree map[string]any
	if err := json.Unmarshal(data, &tree); err != nil {
		t.Fatalf("unmarshal statement: %v", err)
	}
	predicate, ok := tree["predicate"].(map[string]any)
	if !ok {
		t.Fatalf("tree[\"predicate\"] is not a JSON object")
	}
	delete(predicate, "stage")

	mutated, err := json.Marshal(tree)
	if err != nil {
		t.Fatalf("marshal mutated tree: %v", err)
	}

	verr := ledger.ValidateStatementJSON(mutated)
	if verr == nil {
		t.Fatalf("ValidateStatementJSON: want error, got nil")
	}
	var ve *ledger.ValidationError
	if !errors.As(verr, &ve) {
		t.Fatalf("ValidateStatementJSON: want *ValidationError, got %T: %v", verr, verr)
	}
	const want = "/predicate"
	if ve.Pointer != want {
		t.Errorf("Pointer = %q, want %q", ve.Pointer, want)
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
