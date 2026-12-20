package ledger_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/ledger"
)

// wantTimeLayout mirrors the fixed-precision UTC format every predicate
// timestamp is rendered with. Duplicated here (rather than importing an
// unexported constant) so this test's expectation is built independently
// of the package's own formatting code.
const wantTimeLayout = "2006-01-02T15:04:05.000Z"

func TestBuild_RoundTripsEveryField(t *testing.T) {
	specRef := "https://github.com/acme/widget/issues/42"
	pullRequest := "https://github.com/acme/widget/pull/7"
	usd := 1.23
	supersedes := strings.Repeat("1", 64) // a sha256-hex-shaped placeholder digest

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
		Supersedes: &supersedes,
	}

	stmt, err := ledger.Build(in)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}

	const wantCommit = "a3f1c9e2b7d4e6f0a1c8b5d9e2f4a6c8b0d2e4f6"

	// AC2/AC3 require the round trip on the decoded *signed* payload —
	// the bytes a verifier actually receives — not only on the Go value
	// Build returned before signing.
	env, err := ledger.Sign(context.Background(), deterministicSigner("roundtrip-key"), stmt)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	got := decodeStatementTree(t, env)

	// want is built from the Input literal above and known constants
	// alone — never from stmt or Build's output — so a bug that corrupts
	// a field identically on both the production and the expectation
	// side cannot hide a regression.
	want := map[string]any{
		"_type": "https://in-toto.io/Statement/v1",
		"subject": []any{
			map[string]any{
				"name":   "commit",
				"digest": map[string]any{"gitCommit": wantCommit},
			},
		},
		"predicateType": "https://csfs.dev/evidence/v0.1",
		"predicate": map[string]any{
			"factory": map[string]any{
				"name":        in.Factory.Name,
				"csfsVersion": in.Factory.CSFSVersion,
			},
			"run": map[string]any{
				"id":        in.Run.ID,
				"startedAt": in.Run.StartedAt.UTC().Format(wantTimeLayout),
				"endedAt":   in.Run.EndedAt.UTC().Format(wantTimeLayout),
			},
			"agent": map[string]any{
				"name":    in.Agent.Name,
				"role":    in.Agent.Role,
				"model":   in.Agent.Model,
				"harness": in.Agent.Harness,
			},
			"specRef": specRef,
			"stage":   in.Stage,
			"approvals": []any{
				map[string]any{
					"name": in.Approvals[0].Name,
					"kind": in.Approvals[0].Kind,
					"approvers": []any{
						map[string]any{
							"id":        in.Approvals[0].Approvers[0].ID,
							"name":      in.Approvals[0].Approvers[0].Name,
							"decision":  in.Approvals[0].Approvers[0].Decision,
							"decidedAt": in.Approvals[0].Approvers[0].DecidedAt.UTC().Format(wantTimeLayout),
						},
					},
				},
			},
			"checks": []any{
				map[string]any{
					"name":    in.Checks[0].Name,
					"command": in.Checks[0].Command,
					"outcome": "passed",
					"attempts": []any{
						map[string]any{
							"number":          float64(in.Checks[0].Attempts[0].Number),
							"exitCode":        float64(in.Checks[0].Attempts[0].ExitCode),
							"durationSeconds": in.Checks[0].Attempts[0].DurationSeconds,
						},
						map[string]any{
							"number":          float64(in.Checks[0].Attempts[1].Number),
							"exitCode":        float64(in.Checks[0].Attempts[1].ExitCode),
							"durationSeconds": in.Checks[0].Attempts[1].DurationSeconds,
						},
					},
				},
			},
			"scenarios": map[string]any{
				"suite":        in.Scenarios.Suite,
				"satisfaction": in.Scenarios.Satisfaction,
				"failed":       []any{"case-3"},
			},
			"cost": map[string]any{
				"inputTokens":  float64(in.Cost.InputTokens),
				"outputTokens": float64(in.Cost.OutputTokens),
				"retries":      float64(in.Cost.Retries),
				"usdEstimate":  usd,
			},
			"changeRefs": map[string]any{
				"commit":      in.ChangeRefs.Commit,
				"pullRequest": pullRequest,
				"repository": map[string]any{
					"codeHost": in.ChangeRefs.CodeHost,
					"owner":    in.ChangeRefs.Owner,
					"name":     in.ChangeRefs.Name,
				},
			},
			"supersedes": supersedes,
		},
	}

	if !reflect.DeepEqual(got, want) {
		gotJSON, _ := json.MarshalIndent(got, "", "  ")
		wantJSON, _ := json.MarshalIndent(want, "", "  ")
		t.Errorf("decoded statement does not match the Input-derived expectation.\ngot:\n%s\nwant:\n%s", gotJSON, wantJSON)
	}
}
