package ledger

import (
	"fmt"
	"strings"
	"time"
)

const (
	statementType = "https://in-toto.io/Statement/v1"
	evidenceType  = "https://csfs.dev/evidence/v0.1"

	// timeLayout formats every predicate timestamp UTC with a fixed
	// 3-digit fractional-second count, so two Builds of the same
	// time.Time values produce byte-identical strings.
	timeLayout = "2006-01-02T15:04:05.000Z"
)

// Build assembles in's data into a Statement and validates it against the
// CSFS evidence schema's $defs/statement before returning it. It never
// returns a non-zero Statement alongside a non-nil error.
func Build(in Input) (Statement, error) {
	checks, err := buildChecks(in.Checks)
	if err != nil {
		return Statement{}, err
	}

	stmt := Statement{
		Type: statementType,
		Subject: []Subject{{
			Name:   "commit",
			Digest: SubjectDigest{GitCommit: strings.ToLower(in.ChangeRefs.Commit)},
		}},
		PredicateType: evidenceType,
		Predicate: Predicate{
			Factory: PredFactory{Name: in.Factory.Name, CSFSVersion: in.Factory.CSFSVersion},
			Run: PredRun{
				ID:        in.Run.ID,
				StartedAt: formatTime(in.Run.StartedAt),
				EndedAt:   formatTime(in.Run.EndedAt),
			},
			Agent: PredAgent{
				Name:    in.Agent.Name,
				Role:    in.Agent.Role,
				Model:   in.Agent.Model,
				Harness: in.Agent.Harness,
			},
			SpecRef:    in.SpecRef,
			Stage:      in.Stage,
			Approvals:  buildApprovals(in.Approvals),
			Checks:     checks,
			Scenarios:  buildScenarios(in.Scenarios),
			Cost:       buildCost(in.Cost),
			ChangeRefs: buildChangeRefs(in.ChangeRefs),
			Supersedes: in.Supersedes,
			XOnrise:    buildXOnrise(in.Run.SandboxLevel),
		},
	}

	if _, err := validateStatement(stmt); err != nil {
		return Statement{}, err
	}
	return stmt, nil
}

func formatTime(t time.Time) string {
	return t.UTC().Format(timeLayout)
}

func buildApprovals(in []ApprovalInput) []PredApproval {
	out := make([]PredApproval, 0, len(in))
	for _, a := range in {
		approvers := make([]PredApprover, 0, len(a.Approvers))
		for _, ap := range a.Approvers {
			approvers = append(approvers, PredApprover{
				ID:        ap.ID,
				Name:      ap.Name,
				Decision:  ap.Decision,
				DecidedAt: formatTime(ap.DecidedAt),
			})
		}
		out = append(out, PredApproval{Name: a.Name, Kind: a.Kind, Approvers: approvers})
	}
	return out
}

// buildChecks maps each caller-grouped CheckInput (one entry per check
// name) into a PredCheck, computing its aggregate outcome from Attempts.
// It returns a *ValidationError if two entries share a Name, the one
// structural rule the schema itself cannot express.
func buildChecks(in []CheckInput) ([]PredCheck, error) {
	seen := make(map[string]bool, len(in))
	out := make([]PredCheck, 0, len(in))
	for _, c := range in {
		if seen[c.Name] {
			return nil, &ValidationError{
				Pointer: "/predicate/checks",
				Err:     fmt.Errorf("duplicate check name %q", c.Name),
			}
		}
		seen[c.Name] = true
		out = append(out, PredCheck{
			Name:     c.Name,
			Command:  c.Command,
			Outcome:  checkOutcome(c),
			Attempts: buildAttempts(c.Attempts),
		})
	}
	return out, nil
}

// checkOutcome implements the spec's grouping rule: "failed" if any
// attempt failed and no later (higher-Number) attempt in that check
// passed, else "passed" — equivalently, the highest-Number attempt's
// Passed value decides it, since a later pass overrides any earlier
// failure and a later fail leaves no later attempt to override it.
// "skipped" overrides both whenever the caller marks the whole check
// skipped.
func checkOutcome(c CheckInput) string {
	if c.Skipped {
		return "skipped"
	}
	if len(c.Attempts) == 0 {
		// The schema's minItems: 1 on attempts rejects this; Build's own
		// validation step reports it with a proper JSON Pointer.
		return "failed"
	}
	last := c.Attempts[0]
	for _, a := range c.Attempts[1:] {
		if a.Number > last.Number {
			last = a
		}
	}
	if last.Passed {
		return "passed"
	}
	return "failed"
}

func buildAttempts(in []CheckAttemptInput) []PredCheckAttempt {
	out := make([]PredCheckAttempt, 0, len(in))
	for _, a := range in {
		out = append(out, PredCheckAttempt{
			Number:          a.Number,
			ExitCode:        a.ExitCode,
			DurationSeconds: a.DurationSeconds,
		})
	}
	return out
}

func buildScenarios(in *ScenariosInput) *PredScenarios {
	if in == nil {
		return nil
	}
	failed := make([]string, len(in.Failed))
	copy(failed, in.Failed)
	return &PredScenarios{Suite: in.Suite, Satisfaction: in.Satisfaction, Failed: failed}
}

func buildCost(in CostInput) PredCost {
	return PredCost(in)
}

func buildXOnrise(sandboxLevel *int) *PredXOnrise {
	if sandboxLevel == nil {
		return nil
	}
	return &PredXOnrise{SandboxLevel: *sandboxLevel}
}

func buildChangeRefs(in ChangeRefsInput) PredChangeRefs {
	return PredChangeRefs{
		Commit:      in.Commit,
		PullRequest: in.PullRequest,
		Repository: PredRepository{
			CodeHost: in.CodeHost,
			Owner:    in.Owner,
			Name:     in.Name,
		},
	}
}
