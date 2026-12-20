package ledger_test

import (
	"encoding/json"
	"testing"

	"github.com/onrise-factory/runtime/internal/ledger"
)

func TestBuild_PreservesFailedCheckAndRejectedApproval(t *testing.T) {
	in := baseValidInput()
	in.Approvals[0].Approvers[0].Decision = "rejected"
	in.Checks[0].Attempts = []ledger.CheckAttemptInput{
		{Number: 1, ExitCode: 1, DurationSeconds: 3.2, Passed: false},
	}

	stmt, err := ledger.Build(in)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	p := stmt.Predicate
	if len(p.Approvals) != 1 || len(p.Approvals[0].Approvers) != 1 {
		t.Fatalf("approvals = %+v", p.Approvals)
	}
	if got := p.Approvals[0].Approvers[0].Decision; got != "rejected" {
		t.Errorf("approvers[0].decision = %q, want %q", got, "rejected")
	}

	if len(p.Checks) != 1 {
		t.Fatalf("checks = %+v", p.Checks)
	}
	if got := p.Checks[0].Outcome; got != "failed" {
		t.Errorf("checks[0].outcome = %q, want %q", got, "failed")
	}
	if len(p.Checks[0].Attempts) != 1 || p.Checks[0].Attempts[0].ExitCode != 1 {
		t.Errorf("checks[0].attempts = %+v", p.Checks[0].Attempts)
	}
}

func TestBuild_ZeroCostInputYieldsZeroedCostObject(t *testing.T) {
	in := baseValidInput()
	in.Cost = ledger.CostInput{}

	stmt, err := ledger.Build(in)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	cost := stmt.Predicate.Cost
	if cost.InputTokens != 0 || cost.OutputTokens != 0 || cost.Retries != 0 {
		t.Errorf("cost = %+v, want all zero", cost)
	}
	if cost.USDEstimate != nil {
		t.Errorf("cost.USDEstimate = %v, want nil", *cost.USDEstimate)
	}

	data, err := json.Marshal(stmt)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var tree map[string]any
	if err := json.Unmarshal(data, &tree); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	costTree := tree["predicate"].(map[string]any)["cost"].(map[string]any)
	if _, ok := costTree["usdEstimate"]; ok {
		t.Errorf("predicate.cost has a usdEstimate key, want it omitted entirely")
	}
	for _, key := range []string{"inputTokens", "outputTokens", "retries"} {
		v, ok := costTree[key]
		if !ok {
			t.Errorf("predicate.cost missing %q", key)
			continue
		}
		if n, ok := v.(float64); !ok || n != 0 {
			t.Errorf("predicate.cost.%s = %v, want 0", key, v)
		}
	}
}
