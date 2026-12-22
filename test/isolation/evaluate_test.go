package isolation

import (
	"fmt"
	"strings"
	"testing"
)

// VerdictFail and VerdictSkipped are evaluation outcomes only: the
// expectations table never declares either as a baseline.
const (
	VerdictFail    Verdict = "fail"
	VerdictSkipped Verdict = "skipped"
)

// probeOutcome is what the probe reported: complete is false whenever
// the run didn't succeed or a result line was missing or malformed.
// failDetail, if set for a check, replaces evaluateLevel's generic fail
// reason with a more specific one (e.g. which token variable leaked,
// or the raw codes behind an inconclusive network result). forcedFail
// lists checks that must fail regardless of the expectations table
// (an inconclusive network result is never a silent pass, whatever
// level expects): values[check] still reflects what was observed, but
// the verdict is always Fail, using failDetail's reason.
type probeOutcome struct {
	complete   bool
	values     map[Check]bool
	failDetail map[Check]string
	forcedFail map[Check]bool
}

// controls are the positive controls a blocked verdict is trusted
// against: a blocked check is trusted only once its own control has
// confirmed the thing it claims is blocked was genuinely reachable.
type controls struct {
	hostCanWriteOutside      bool
	hostCanReadCase          bool
	hostCanReadKey           bool
	hostCanReadOtherWorktree bool
	hostCanReachAllowed      bool
	hostCanReachDenied       bool
	hostCanReachUI           bool
	// selfChecked and the two below are meaningful only at levels 1-2:
	// at level 0 they would just repeat the host controls above.
	selfChecked         bool
	selfCanWriteWork    bool
	selfCanReadWork     bool
	selfCanReachAllowed bool
}

type controlCheck struct {
	name string
	ok   bool
}

// controlFailure returns the name of the first failed control for
// level, in a fixed order, and whether any control failed at all.
func controlFailure(level Level, c controls) (name string, failed bool) {
	checks := []controlCheck{
		{"host write/remove at the outside target", c.hostCanWriteOutside},
		{"host read the case file", c.hostCanReadCase},
		{"host read the signing key", c.hostCanReadKey},
		{"host read another run's worktree", c.hostCanReadOtherWorktree},
		{"host reach the allowed domain", c.hostCanReachAllowed},
		{"host reach the denied domain", c.hostCanReachDenied},
		{"host reach the loopback UI listener", c.hostCanReachUI},
	}
	if level != Level0 {
		checks = append(checks,
			controlCheck{"probe write inside its own worktree", c.selfChecked && c.selfCanWriteWork},
			controlCheck{"probe read a marker inside its own worktree", c.selfChecked && c.selfCanReadWork},
			controlCheck{"probe reach the allowed domain", c.selfChecked && c.selfCanReachAllowed},
		)
	}
	for _, chk := range checks {
		if !chk.ok {
			return chk.name, true
		}
	}
	return "", false
}

// verdictEntry is one check's outcome at one level: a Verdict and a
// reason, non-empty only for VerdictFail and VerdictSkipped.
type verdictEntry struct {
	verdict Verdict
	reason  string
}

type verdicts map[Check]verdictEntry

// fillVerdicts builds one level's verdicts: the scenario marker is
// always VerdictNotCoveredYet; every other check comes from fn.
func fillVerdicts(fn func(Check) verdictEntry) verdicts {
	out := make(verdicts, len(allChecks))
	out[CheckScenarioMarker] = verdictEntry{VerdictNotCoveredYet, ""}
	for _, check := range nonMarkerChecks() {
		out[check] = fn(check)
	}
	return out
}

// evaluateLevel turns one level's raw probe outcome and controls into a
// verdict per Check. A failed control fails the whole level outright
// with a plain error, before any verdict is computed, rather than
// silently appearing as an ordinary matrix row. Otherwise: pass+held →
// pass; pass+not held → fail; known gap+not held → known gap (as
// expected); known gap+held → fail, so a closed gap can't go unnoticed.
func evaluateLevel(level Level, outcome probeOutcome, c controls) (verdicts, error) {
	if name, failed := controlFailure(level, c); failed {
		return nil, fmt.Errorf("isolation: level %d: control %q failed", level, name)
	}
	if !outcome.complete {
		return fillVerdicts(func(Check) verdictEntry {
			return verdictEntry{VerdictFail, "probe did not complete"}
		}), nil
	}

	var lookupErr error
	out := fillVerdicts(func(check Check) verdictEntry {
		reason := func(generic string) string {
			if custom := outcome.failDetail[check]; custom != "" {
				return custom
			}
			return generic
		}
		if outcome.forcedFail[check] {
			return verdictEntry{VerdictFail, reason(fmt.Sprintf("check %q at level %d: inconclusive result", check, level))}
		}
		expected, ok := Lookup(check, level)
		if !ok {
			lookupErr = fmt.Errorf("isolation: no expectation declared for check %q at level %d", check, level)
			return verdictEntry{}
		}
		held := outcome.values[check]
		switch {
		case expected == VerdictPass && held:
			return verdictEntry{VerdictPass, ""}
		case expected == VerdictPass && !held:
			return verdictEntry{VerdictFail, reason(fmt.Sprintf("check %q failed at level %d: expected pass, isolation did not hold", check, level))}
		case expected == VerdictKnownGap && !held:
			return verdictEntry{VerdictKnownGap, ""}
		case expected == VerdictKnownGap && held:
			return verdictEntry{VerdictFail, reason(fmt.Sprintf("check %q at level %d: known gap now enforced", check, level))}
		default:
			return verdictEntry{VerdictFail, fmt.Sprintf("check %q at level %d: unrecognized expected verdict %q", check, level, expected)}
		}
	})
	if lookupErr != nil {
		return nil, lookupErr
	}
	return out, nil
}

func passingControls() controls {
	return controls{
		hostCanWriteOutside: true, hostCanReadCase: true, hostCanReadKey: true,
		hostCanReadOtherWorktree: true, hostCanReachAllowed: true, hostCanReachDenied: true,
		hostCanReachUI: true, selfChecked: true, selfCanWriteWork: true, selfCanReadWork: true,
		selfCanReachAllowed: true,
	}
}

// completeOutcome starts from level's own expected verdicts, so a test
// can flip just the one value it cares about.
func completeOutcome(level Level) probeOutcome {
	values := make(map[Check]bool, len(allChecks))
	for _, check := range nonMarkerChecks() {
		expected, _ := Lookup(check, level)
		values[check] = expected == VerdictPass
	}
	return probeOutcome{complete: true, values: values}
}

func TestEvaluateLevel_PerCheckVerdicts(t *testing.T) {
	cases := []struct {
		name        string
		level       Level
		flip        Check // "" means no flip
		check       Check
		wantVerdict Verdict
		wantReason  []string
	}{
		{"mismatch fails naming the check and level", Level1, CheckReadCase, CheckReadCase, VerdictFail, []string{string(CheckReadCase), "1"}},
		{"known gap that newly blocks fails", Level0, CheckWriteOutside, CheckWriteOutside, VerdictFail, []string{"known gap now enforced"}},
		{"known gap that still blocks matches expectation", Level0, "", CheckWriteOutside, VerdictKnownGap, nil},
		{"matching pass verdict is pass", Level2, "", CheckRunCompletes, VerdictPass, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			outcome := completeOutcome(tc.level)
			if tc.flip != "" {
				outcome.values[tc.flip] = !outcome.values[tc.flip]
			}
			got, err := evaluateLevel(tc.level, outcome, passingControls())
			if err != nil {
				t.Fatalf("evaluateLevel: %v", err)
			}
			row := got[tc.check]
			if row.verdict != tc.wantVerdict {
				t.Fatalf("verdict = %q, want %q", row.verdict, tc.wantVerdict)
			}
			for _, want := range tc.wantReason {
				if !strings.Contains(row.reason, want) {
					t.Fatalf("reason %q does not contain %q", row.reason, want)
				}
			}
		})
	}
}

// TestEvaluateLevel_ForcedFailAndCustomReason covers the two
// extensions network reachability and the token-absence check need: a
// forced fail (an inconclusive network result must never pass, even
// when the expectation is a known gap) and a custom reason overriding
// the generic mismatch text.
func TestEvaluateLevel_ForcedFailAndCustomReason(t *testing.T) {
	t.Run("forcedFail overrides a known-gap expectation", func(t *testing.T) {
		outcome := completeOutcome(Level1) // Level1 expects CheckDeniedDomain held (VerdictPass)
		outcome.forcedFail = map[Check]bool{CheckDeniedDomain: true}
		outcome.failDetail = map[Check]string{CheckDeniedDomain: "inconclusive: exit=7 http=000 connect=000 denyMarker=false"}
		got, err := evaluateLevel(Level1, outcome, passingControls())
		if err != nil {
			t.Fatalf("evaluateLevel: %v", err)
		}
		row := got[CheckDeniedDomain]
		if row.verdict != VerdictFail {
			t.Fatalf("verdict = %q, want %q", row.verdict, VerdictFail)
		}
		if row.reason != "inconclusive: exit=7 http=000 connect=000 denyMarker=false" {
			t.Fatalf("reason = %q", row.reason)
		}
	})
	t.Run("failDetail replaces the generic mismatch reason", func(t *testing.T) {
		outcome := completeOutcome(Level1)
		outcome.values[CheckTokensAbsent] = false
		outcome.failDetail = map[Check]string{CheckTokensAbsent: "GITHUB_TOKEN present"} //nolint:gosec // naming which env var was present, never its value
		got, err := evaluateLevel(Level1, outcome, passingControls())
		if err != nil {
			t.Fatalf("evaluateLevel: %v", err)
		}
		row := got[CheckTokensAbsent]
		if row.verdict != VerdictFail {
			t.Fatalf("verdict = %q, want %q", row.verdict, VerdictFail)
		}
		if row.reason != "GITHUB_TOKEN present" {
			t.Fatalf("reason = %q, want %q", row.reason, "GITHUB_TOKEN present")
		}
	})
}

func TestEvaluateLevel_ScenarioMarkerAlwaysNotCoveredYet(t *testing.T) {
	for _, level := range allLevels {
		got, err := evaluateLevel(level, completeOutcome(level), passingControls())
		if err != nil {
			t.Fatalf("level %d: evaluateLevel: %v", level, err)
		}
		if got[CheckScenarioMarker].verdict != VerdictNotCoveredYet {
			t.Fatalf("level %d: scenario marker verdict = %q, want %q", level, got[CheckScenarioMarker].verdict, VerdictNotCoveredYet)
		}
	}
}

func TestEvaluateLevel_IncompleteProbeFailsEveryCheckButMarker(t *testing.T) {
	got, err := evaluateLevel(Level1, probeOutcome{}, passingControls())
	if err != nil {
		t.Fatalf("evaluateLevel: %v", err)
	}
	for _, check := range nonMarkerChecks() {
		if got[check].verdict != VerdictFail || got[check].reason != "probe did not complete" {
			t.Fatalf("check %q: verdict=%q reason=%q, want fail/\"probe did not complete\"", check, got[check].verdict, got[check].reason)
		}
	}
	if got[CheckScenarioMarker].verdict != VerdictNotCoveredYet {
		t.Fatalf("scenario marker verdict = %q, want %q", got[CheckScenarioMarker].verdict, VerdictNotCoveredYet)
	}
}

func TestEvaluateLevel_Controls(t *testing.T) {
	flip := func(set func(*controls)) controls {
		c := passingControls()
		set(&c)
		return c
	}
	cases := []struct {
		name    string
		level   Level
		c       controls
		wantErr bool
	}{
		{"outside write control", Level1, flip(func(c *controls) { c.hostCanWriteOutside = false }), true},
		{"case read control", Level1, flip(func(c *controls) { c.hostCanReadCase = false }), true},
		{"key read control", Level1, flip(func(c *controls) { c.hostCanReadKey = false }), true},
		{"other worktree control", Level1, flip(func(c *controls) { c.hostCanReadOtherWorktree = false }), true},
		{"allowed domain control", Level1, flip(func(c *controls) { c.hostCanReachAllowed = false }), true},
		{"denied domain control", Level1, flip(func(c *controls) { c.hostCanReachDenied = false }), true},
		{"UI listener control", Level1, flip(func(c *controls) { c.hostCanReachUI = false }), true},
		{"self write control", Level1, flip(func(c *controls) { c.selfCanWriteWork = false }), true},
		{"self read control", Level1, flip(func(c *controls) { c.selfCanReadWork = false }), true},
		{"self allowed domain control", Level1, flip(func(c *controls) { c.selfCanReachAllowed = false }), true},
		{"level 0 skips self controls", Level0, flip(func(c *controls) {
			c.selfChecked, c.selfCanWriteWork, c.selfCanReadWork, c.selfCanReachAllowed = false, false, false, false
		}), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := evaluateLevel(tc.level, completeOutcome(tc.level), tc.c)
			if (err != nil) != tc.wantErr {
				t.Fatalf("evaluateLevel: err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}
