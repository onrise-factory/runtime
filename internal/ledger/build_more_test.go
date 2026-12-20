package ledger_test

import (
	"context"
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

	// AC7 requires both to survive on the decoded *signed* payload, not
	// only on the Go value Build returned before signing.
	env, err := ledger.Sign(context.Background(), deterministicSigner("failed-check-key"), stmt)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	tree := decodeStatementTree(t, env)
	predicate, _ := tree["predicate"].(map[string]any)
	if predicate == nil {
		t.Fatalf("decoded predicate is missing or not an object")
	}

	decodedApprovals, _ := predicate["approvals"].([]any)
	if len(decodedApprovals) != 1 {
		t.Fatalf("decoded approvals length = %d", len(decodedApprovals))
	}
	decodedApprovers, _ := decodedApprovals[0].(map[string]any)["approvers"].([]any)
	if len(decodedApprovers) != 1 {
		t.Fatalf("decoded approvers length = %d", len(decodedApprovers))
	}
	decodedApprover0, _ := decodedApprovers[0].(map[string]any)
	if got, _ := decodedApprover0["decision"].(string); got != "rejected" {
		t.Errorf("decoded approvers[0].decision = %q, want %q", got, "rejected")
	}

	decodedChecks, _ := predicate["checks"].([]any)
	if len(decodedChecks) != 1 {
		t.Fatalf("decoded checks length = %d", len(decodedChecks))
	}
	decodedCheck0, _ := decodedChecks[0].(map[string]any)
	if got, _ := decodedCheck0["outcome"].(string); got != "failed" {
		t.Errorf("decoded checks[0].outcome = %q, want %q", got, "failed")
	}
	decodedAttempts, _ := decodedCheck0["attempts"].([]any)
	if len(decodedAttempts) != 1 {
		t.Fatalf("decoded checks[0].attempts length = %d", len(decodedAttempts))
	}
	decodedAttempt0, _ := decodedAttempts[0].(map[string]any)
	if got, _ := decodedAttempt0["exitCode"].(float64); got != 1 {
		t.Errorf("decoded checks[0].attempts[0].exitCode = %v, want 1", decodedAttempt0["exitCode"])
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

func TestBuild_SandboxLevelSetsXOnrisePredicate(t *testing.T) {
	in := baseValidInput()
	level := 2
	in.Run.SandboxLevel = &level

	stmt, err := ledger.Build(in)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	data, err := json.Marshal(stmt)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var tree map[string]any
	if err := json.Unmarshal(data, &tree); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	predicate, _ := tree["predicate"].(map[string]any)
	xOnrise, ok := predicate["x-onrise"].(map[string]any)
	if !ok {
		t.Fatalf("predicate has no x-onrise object: %+v", predicate)
	}
	got, ok := xOnrise["sandboxLevel"].(float64)
	if !ok || int(got) != level {
		t.Errorf("predicate[\"x-onrise\"][\"sandboxLevel\"] = %v, want %d", xOnrise["sandboxLevel"], level)
	}
}

func TestBuild_NilSandboxLevelOmitsXOnrise(t *testing.T) {
	in := baseValidInput()
	in.Run.SandboxLevel = nil

	stmt, err := ledger.Build(in)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	data, err := json.Marshal(stmt)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var tree map[string]any
	if err := json.Unmarshal(data, &tree); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	predicate, _ := tree["predicate"].(map[string]any)
	if _, ok := predicate["x-onrise"]; ok {
		t.Errorf("predicate has an x-onrise key with a nil Run.SandboxLevel, want it omitted entirely: %+v", predicate)
	}
}
