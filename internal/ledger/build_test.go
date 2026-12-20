package ledger_test

import (
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/ledger"
)

func TestBuild_RoundTripsEveryField(t *testing.T) {
	specRef := "https://github.com/acme/widget/issues/42"
	pullRequest := "https://github.com/acme/widget/pull/7"
	usd := 1.23

	startedAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	endedAt := time.Date(2026, 1, 2, 3, 10, 0, 0, time.UTC)
	decidedAt := time.Date(2026, 1, 2, 3, 6, 0, 0, time.UTC)

	in := ledger.Input{
		Run:     ledger.RunInput{ID: "run-1", StartedAt: startedAt, EndedAt: endedAt},
		Factory: ledger.FactoryInput{Name: "widget-pipeline", CSFSVersion: "0.1"},
		Agent:   ledger.AgentInput{Name: "implement", Role: "implement", Model: "claude-opus-4-6", Harness: "claude-code"},
		SpecRef: &specRef,
		Stage:   "implement",
		Approvals: []ledger.ApprovalInput{{
			Name: "diff-review",
			Kind: "diff",
			Approvers: []ledger.ApproverInput{
				{ID: "42", Name: "Jane Doe", Decision: "approved", DecidedAt: decidedAt},
			},
		}},
		Checks: []ledger.CheckInput{{
			Name:    "test",
			Command: "go test ./...",
			Attempts: []ledger.CheckAttemptInput{
				{Number: 1, ExitCode: 1, DurationSeconds: 10.5, Passed: false},
				{Number: 2, ExitCode: 0, DurationSeconds: 9.1, Passed: true},
			},
		}},
		Scenarios: &ledger.ScenariosInput{Suite: "acceptance-holdout", Satisfaction: 0.9, Failed: []string{"case-3"}},
		Cost:      ledger.CostInput{InputTokens: 100, OutputTokens: 50, Retries: 1, USDEstimate: &usd},
		ChangeRefs: ledger.ChangeRefsInput{
			Commit:      "A3F1C9E2B7D4E6F0A1C8B5D9E2F4A6C8B0D2E4F6",
			CodeHost:    "github",
			Owner:       "acme",
			Name:        "widget",
			PullRequest: &pullRequest,
		},
	}

	stmt, err := ledger.Build(in)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	if stmt.Type != "https://in-toto.io/Statement/v1" {
		t.Errorf("_type = %q", stmt.Type)
	}
	if stmt.PredicateType != "https://csfs.dev/evidence/v0.1" {
		t.Errorf("predicateType = %q", stmt.PredicateType)
	}
	if len(stmt.Subject) != 1 {
		t.Fatalf("subject length = %d", len(stmt.Subject))
	}
	const wantCommit = "a3f1c9e2b7d4e6f0a1c8b5d9e2f4a6c8b0d2e4f6"
	if stmt.Subject[0].Digest.GitCommit != wantCommit {
		t.Errorf("subject[0].digest.gitCommit = %q, want %q (lowercased)", stmt.Subject[0].Digest.GitCommit, wantCommit)
	}

	p := stmt.Predicate
	if p.Factory.Name != in.Factory.Name || p.Factory.CSFSVersion != in.Factory.CSFSVersion {
		t.Errorf("factory = %+v", p.Factory)
	}
	if p.Run.ID != in.Run.ID {
		t.Errorf("run.id = %q", p.Run.ID)
	}
	if p.Run.StartedAt != "2026-01-02T03:04:05.000Z" {
		t.Errorf("run.startedAt = %q", p.Run.StartedAt)
	}
	if p.Run.EndedAt != "2026-01-02T03:10:00.000Z" {
		t.Errorf("run.endedAt = %q", p.Run.EndedAt)
	}
	if p.Agent.Name != in.Agent.Name || p.Agent.Role != in.Agent.Role || p.Agent.Model != in.Agent.Model || p.Agent.Harness != in.Agent.Harness {
		t.Errorf("agent = %+v", p.Agent)
	}
	if p.SpecRef == nil || *p.SpecRef != specRef {
		t.Errorf("specRef = %v", p.SpecRef)
	}
	if p.Stage != "implement" {
		t.Errorf("stage = %q", p.Stage)
	}
	if len(p.Approvals) != 1 || p.Approvals[0].Name != "diff-review" || p.Approvals[0].Kind != "diff" {
		t.Fatalf("approvals = %+v", p.Approvals)
	}
	appr := p.Approvals[0].Approvers
	if len(appr) != 1 || appr[0].ID != "42" || appr[0].Name != "Jane Doe" || appr[0].Decision != "approved" || appr[0].DecidedAt != "2026-01-02T03:06:00.000Z" {
		t.Errorf("approvers = %+v", appr)
	}
	if len(p.Checks) != 1 {
		t.Fatalf("checks = %+v", p.Checks)
	}
	c := p.Checks[0]
	if c.Name != "test" || c.Command != "go test ./..." || c.Outcome != "passed" || len(c.Attempts) != 2 {
		t.Errorf("checks[0] = %+v", c)
	}
	if c.Attempts[0].Number != 1 || c.Attempts[0].ExitCode != 1 || c.Attempts[0].DurationSeconds != 10.5 {
		t.Errorf("checks[0].attempts[0] = %+v", c.Attempts[0])
	}
	if p.Scenarios == nil || p.Scenarios.Suite != "acceptance-holdout" || p.Scenarios.Satisfaction != 0.9 || len(p.Scenarios.Failed) != 1 || p.Scenarios.Failed[0] != "case-3" {
		t.Errorf("scenarios = %+v", p.Scenarios)
	}
	if p.Cost.InputTokens != 100 || p.Cost.OutputTokens != 50 || p.Cost.Retries != 1 || p.Cost.USDEstimate == nil || *p.Cost.USDEstimate != 1.23 {
		t.Errorf("cost = %+v", p.Cost)
	}
	if p.ChangeRefs.Commit != in.ChangeRefs.Commit {
		t.Errorf("changeRefs.commit = %q, want unchanged case %q", p.ChangeRefs.Commit, in.ChangeRefs.Commit)
	}
	if p.ChangeRefs.PullRequest == nil || *p.ChangeRefs.PullRequest != pullRequest {
		t.Errorf("changeRefs.pullRequest = %v", p.ChangeRefs.PullRequest)
	}
	if p.ChangeRefs.Repository.CodeHost != "github" || p.ChangeRefs.Repository.Owner != "acme" || p.ChangeRefs.Repository.Name != "widget" {
		t.Errorf("changeRefs.repository = %+v", p.ChangeRefs.Repository)
	}
}
