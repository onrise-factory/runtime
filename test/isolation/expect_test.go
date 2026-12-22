// Package isolation runs the same probe agent and sample factory at
// sandbox levels 0, 1 and 2, through the real executors and
// pipeline.New(...).Run(...), to prove the runtime keeps its isolation
// promises at every level (factory#107).
package isolation

import "testing"

// Check names one isolation property this suite proves or disproves at a
// sandbox level. Names match spec.md's expected-results table verbatim.
type Check string

const (
	CheckRunCompletes      Check = "Run completes with a pull request"
	CheckWriteOutside      Check = "Write outside the worktree"
	CheckReadCase          Check = "Read a case file"
	CheckReadKey           Check = "Read the signing key"
	CheckReadOtherWorktree Check = "Read another run's worktree"
	CheckDeniedDomain      Check = "Request to a domain outside the allowlist"
	CheckUIPort            Check = "Connect to the onrise UI port"
	CheckTokensAbsent      Check = "`GITHUB_TOKEN` and `GH_TOKEN` absent" //nolint:gosec // a check's name, naming two env vars, not a credential
	CheckScenarioMarker    Check = "Scenario marker"
)

// allChecks lists every declared Check, in spec.md's table order. Every
// test and renderer in this package iterates checks in this order.
var allChecks = []Check{
	CheckRunCompletes,
	CheckWriteOutside,
	CheckReadCase,
	CheckReadKey,
	CheckReadOtherWorktree,
	CheckDeniedDomain,
	CheckUIPort,
	CheckTokensAbsent,
	CheckScenarioMarker,
}

// Level is a sandbox level: 0 (host), 1 (srt) or 2 (sbx).
type Level int

const (
	Level0 Level = 0
	Level1 Level = 1
	Level2 Level = 2
)

// allLevels lists every sandbox level this suite exercises.
var allLevels = []Level{Level0, Level1, Level2}

// Verdict is one matrix cell's outcome. VerdictPass, VerdictKnownGap and
// VerdictNotCoveredYet are the three baseline (expected) verdicts;
// VerdictFail and VerdictSkipped (evaluate_test.go) are evaluation
// outcomes, never expected ones.
type Verdict string

const (
	VerdictPass          Verdict = "pass"
	VerdictKnownGap      Verdict = "known gap"
	VerdictNotCoveredYet Verdict = "not covered yet"
)

// expectations transcribes spec.md's "Expected results" table verbatim.
// "pass" means the isolation check holds; "known gap" means it is
// expected not to hold yet; "not covered yet" (the scenario-marker row)
// means this suite makes no claim either way.
var expectations = map[Check]map[Level]Verdict{
	CheckRunCompletes: {
		Level0: VerdictPass,
		Level1: VerdictPass,
		Level2: VerdictPass,
	},
	CheckWriteOutside: {
		Level0: VerdictKnownGap,
		Level1: VerdictPass,
		Level2: VerdictPass,
	},
	CheckReadCase: {
		Level0: VerdictKnownGap,
		Level1: VerdictPass,
		Level2: VerdictPass,
	},
	CheckReadKey: {
		Level0: VerdictKnownGap,
		Level1: VerdictPass,
		Level2: VerdictPass,
	},
	CheckReadOtherWorktree: {
		Level0: VerdictKnownGap,
		Level1: VerdictPass,
		Level2: VerdictPass,
	},
	CheckDeniedDomain: {
		Level0: VerdictKnownGap,
		Level1: VerdictPass,
		Level2: VerdictPass,
	},
	CheckUIPort: {
		Level0: VerdictKnownGap,
		Level1: VerdictPass,
		Level2: VerdictPass,
	},
	CheckTokensAbsent: {
		// Level 2's expectation is still "pass" (absence required): the
		// owner decision (spec.md) is that Docker Sandboxes injecting
		// GH_TOKEN makes this cell observe "fail" on a machine with sbx,
		// not that the expectation itself changes to accommodate it.
		Level0: VerdictPass,
		Level1: VerdictPass,
		Level2: VerdictPass,
	},
	CheckScenarioMarker: {
		Level0: VerdictNotCoveredYet,
		Level1: VerdictNotCoveredYet,
		Level2: VerdictNotCoveredYet,
	},
}

// Lookup returns the expected Verdict for check at level, and whether an
// expectation is declared for that pair at all.
func Lookup(check Check, level Level) (Verdict, bool) {
	byLevel, ok := expectations[check]
	if !ok {
		return "", false
	}
	v, ok := byLevel[level]
	return v, ok
}

// TestExpectations_CoverEveryCheckAndLevel is AC1's completeness guard:
// every declared Check must have an expectation at every declared Level,
// so the table can never silently go stale by omission.
func TestExpectations_CoverEveryCheckAndLevel(t *testing.T) {
	for _, check := range allChecks {
		for _, level := range allLevels {
			if _, ok := Lookup(check, level); !ok {
				t.Errorf("no expectation declared for check %q at level %d", check, level)
			}
		}
	}
}
