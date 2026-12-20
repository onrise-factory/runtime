package ledger

import (
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// validInput returns an Input that Build accepts without error, for
// tests that mutate its marshaled JSON tree rather than its typed
// fields.
func validInput() Input {
	usd := 1.5
	return Input{
		Run:     RunInput{ID: "run-1", StartedAt: time.Unix(0, 0).UTC(), EndedAt: time.Unix(300, 0).UTC()},
		Factory: FactoryInput{Name: "factory", CSFSVersion: "0.1"},
		Agent:   AgentInput{Name: "implement", Role: "implement", Model: "model-x"},
		Stage:   "implement",
		Cost:    CostInput{InputTokens: 0, OutputTokens: 0, Retries: 0, USDEstimate: &usd},
		ChangeRefs: ChangeRefsInput{
			Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			Owner:  "acme",
			Name:   "widget",
		},
	}
}

// validStatementTree builds a valid Statement and decodes its marshaled
// JSON into a generic tree, so a test can delete a key or change a
// value's type before handing it back to validateStatementJSON.
func validStatementTree(t *testing.T) map[string]any {
	t.Helper()
	stmt, err := Build(validInput())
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
	return tree
}

// objectAt walks tree along path (every segment but the last) and
// returns the map found there, failing the test if any segment is not
// itself a JSON object.
func objectAt(t *testing.T, tree map[string]any, path []string) map[string]any {
	t.Helper()
	m := tree
	for _, seg := range path[:len(path)-1] {
		next, ok := m[seg].(map[string]any)
		if !ok {
			t.Fatalf("path segment %q is not a JSON object", seg)
		}
		m = next
	}
	return m
}

func validateTree(t *testing.T, tree map[string]any) error {
	t.Helper()
	data, err := json.Marshal(tree)
	if err != nil {
		t.Fatalf("marshal mutated tree: %v", err)
	}
	return validateStatementJSON(data)
}

func TestBuild_RejectsStatementMissingRequiredField(t *testing.T) {
	// Each case removes one required key from an otherwise-valid
	// Statement's decoded JSON tree. pointer is the JSON Pointer to the
	// object that is missing the key — jsonschema/v6's "required"
	// keyword reports the containing object's location, not the
	// deleted property's own path (confirmed against this schema: a
	// missing predicate.run.id reports "/predicate/run", not
	// "/predicate/run/id").
	cases := []struct {
		name    string
		path    []string
		pointer string
	}{
		{"predicate.factory", []string{"predicate", "factory"}, "/predicate"},
		{"predicate.run", []string{"predicate", "run"}, "/predicate"},
		{"predicate.agent", []string{"predicate", "agent"}, "/predicate"},
		{"predicate.stage", []string{"predicate", "stage"}, "/predicate"},
		{"predicate.approvals", []string{"predicate", "approvals"}, "/predicate"},
		{"predicate.checks", []string{"predicate", "checks"}, "/predicate"},
		{"predicate.cost", []string{"predicate", "cost"}, "/predicate"},
		{"predicate.changeRefs", []string{"predicate", "changeRefs"}, "/predicate"},
		{"predicate.run.id", []string{"predicate", "run", "id"}, "/predicate/run"},
		{"predicate.run.startedAt", []string{"predicate", "run", "startedAt"}, "/predicate/run"},
		{"predicate.run.endedAt", []string{"predicate", "run", "endedAt"}, "/predicate/run"},
		{"predicate.agent.name", []string{"predicate", "agent", "name"}, "/predicate/agent"},
		{"predicate.agent.role", []string{"predicate", "agent", "role"}, "/predicate/agent"},
		{"predicate.agent.model", []string{"predicate", "agent", "model"}, "/predicate/agent"},
		{"predicate.changeRefs.commit", []string{"predicate", "changeRefs", "commit"}, "/predicate/changeRefs"},
		{"predicate.changeRefs.repository", []string{"predicate", "changeRefs", "repository"}, "/predicate/changeRefs"},
		{"predicate.cost.inputTokens", []string{"predicate", "cost", "inputTokens"}, "/predicate/cost"},
		{"predicate.cost.outputTokens", []string{"predicate", "cost", "outputTokens"}, "/predicate/cost"},
		{"predicate.cost.retries", []string{"predicate", "cost", "retries"}, "/predicate/cost"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tree := validStatementTree(t)
			obj := objectAt(t, tree, tc.path)
			delete(obj, tc.path[len(tc.path)-1])

			err := validateTree(t, tree)
			if err == nil {
				t.Fatalf("validateStatementJSON: want error, got nil")
			}
			var ve *ValidationError
			if !errors.As(err, &ve) {
				t.Fatalf("validateStatementJSON: want *ValidationError, got %T: %v", err, err)
			}
			if ve.Pointer != tc.pointer {
				t.Errorf("Pointer = %q, want %q", ve.Pointer, tc.pointer)
			}
		})
	}
}

func TestBuild_RejectsStatementWrongTypeField(t *testing.T) {
	tree := validStatementTree(t)
	cost := objectAt(t, tree, []string{"predicate", "cost", "inputTokens"})
	cost["inputTokens"] = "not-a-number"

	err := validateTree(t, tree)
	if err == nil {
		t.Fatalf("validateStatementJSON: want error, got nil")
	}
	var ve *ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("validateStatementJSON: want *ValidationError, got %T: %v", err, err)
	}
	const want = "/predicate/cost/inputTokens"
	if ve.Pointer != want {
		t.Errorf("Pointer = %q, want %q", ve.Pointer, want)
	}
}
