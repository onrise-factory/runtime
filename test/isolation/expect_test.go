// Package isolation runs the same probe agent and sample factory at
// sandbox levels 0, 1 and 2, through the real executors and
// pipeline.New(...).Run(...), to prove the runtime keeps its isolation
// promises at every level.
package isolation

import "testing"

// Check names one isolation property this suite proves or disproves at a
// sandbox level.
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

// allChecks lists every declared Check, in the table order every test and
// renderer in this package follows. CheckScenarioMarker must stay last:
// nonMarkerChecks relies on it.
var allChecks = []Check{
	CheckRunCompletes, CheckWriteOutside, CheckReadCase, CheckReadKey,
	CheckReadOtherWorktree, CheckDeniedDomain, CheckUIPort, CheckTokensAbsent,
	CheckScenarioMarker,
}

// nonMarkerChecks is allChecks without the scenario marker, whose row is
// always "not covered yet" no matter how a level went.
func nonMarkerChecks() []Check {
	return allChecks[:len(allChecks)-1]
}

// Level is a sandbox level: 0 (host), 1 (srt) or 2 (sbx).
type Level int

const (
	Level0 Level = 0
	Level1 Level = 1
	Level2 Level = 2
)

var allLevels = []Level{Level0, Level1, Level2}

// Verdict is one matrix cell's outcome. VerdictPass, VerdictKnownGap and
// VerdictNotCoveredYet are expected (baseline) verdicts; VerdictFail and
// VerdictSkipped (evaluate_test.go) are evaluation outcomes only.
type Verdict string

const (
	VerdictPass          Verdict = "pass"
	VerdictKnownGap      Verdict = "known gap"
	VerdictNotCoveredYet Verdict = "not covered yet"
)

// expectations is the expected-results table: "pass" means the isolation
// check holds, "known gap" means it is expected not to hold yet, and
// "not covered yet" (the scenario marker) means this suite makes no
// claim. Level 2's token-absence cell stays "pass" even though a
// machine with sbx observes "fail" there — that is a documented decision
// about this machine's own sandbox runtime, not a change in what is
// expected.
var expectations = []struct {
	check      Check
	l0, l1, l2 Verdict
}{
	{CheckRunCompletes, VerdictPass, VerdictPass, VerdictPass},
	{CheckWriteOutside, VerdictKnownGap, VerdictPass, VerdictPass},
	{CheckReadCase, VerdictKnownGap, VerdictPass, VerdictPass},
	{CheckReadKey, VerdictKnownGap, VerdictPass, VerdictPass},
	{CheckReadOtherWorktree, VerdictKnownGap, VerdictPass, VerdictPass},
	{CheckDeniedDomain, VerdictKnownGap, VerdictPass, VerdictPass},
	{CheckUIPort, VerdictKnownGap, VerdictPass, VerdictPass},
	{CheckTokensAbsent, VerdictPass, VerdictPass, VerdictPass},
	{CheckScenarioMarker, VerdictNotCoveredYet, VerdictNotCoveredYet, VerdictNotCoveredYet},
}

// Lookup returns the expected Verdict for check at level, and whether an
// expectation is declared for that pair at all.
func Lookup(check Check, level Level) (Verdict, bool) {
	for _, row := range expectations {
		if row.check != check {
			continue
		}
		switch level {
		case Level0:
			return row.l0, true
		case Level1:
			return row.l1, true
		case Level2:
			return row.l2, true
		}
	}
	return "", false
}

// TestExpectations_CoverEveryCheckAndLevel guards against the table
// silently going stale by omission: every declared Check must have an
// expectation at every declared Level.
func TestExpectations_CoverEveryCheckAndLevel(t *testing.T) {
	for _, check := range allChecks {
		for _, level := range allLevels {
			if _, ok := Lookup(check, level); !ok {
				t.Errorf("no expectation declared for check %q at level %d", check, level)
			}
		}
	}
}
