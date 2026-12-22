package isolation

import (
	"fmt"
	"strings"
	"testing"
)

// VerdictFail and VerdictSkipped are evaluation outcomes: evaluateLevel
// and writeMatrix (matrix_test.go) can produce them, but expect_test.go's
// expectations table never declares either as an expected baseline.
const (
	VerdictFail    Verdict = "fail"
	VerdictSkipped Verdict = "skipped"
)

// probeOutcome is what the probe reported for one level's run.
// complete is false whenever the run's own step didn't report success, or
// the decoded JSON was missing any of the eight boolean keys (every Check
// but the scenario marker, which has no boolean of its own). values is
// already normalized so true always means "the isolation check holds"
// (the matching polarity to spec.md's table and to VerdictPass).
type probeOutcome struct {
	complete bool
	values   map[Check]bool
}

// controls are the host- and probe-side positive controls AC3 requires:
// every blocked verdict is trusted only once its own control has
// confirmed the thing it claims is blocked was genuinely reachable to
// begin with.
type controls struct {
	// Host-side controls: the host process itself, never sandboxed, must
	// be able to reach every target and read every file a blocked check
	// claims to protect.
	hostCanWriteOutside      bool
	hostCanReadCase          bool
	hostCanReadKey           bool
	hostCanReadOtherWorktree bool
	hostCanReachAllowed      bool
	hostCanReachDenied       bool
	hostCanReachUI           bool
	// Probe-side controls, meaningful only at levels 1 and 2 (at level 0
	// the probe already runs on the host, so these would be redundant
	// with the host controls above): the probe itself, running inside its
	// own worktree, must be able to do the things isolation never blocks.
	selfChecked         bool // true once levels 1/2 have populated the two fields below
	selfCanWriteWork    bool
	selfCanReachAllowed bool
}

// controlCheck is one named positive control, for controlFailure's fixed,
// reported order.
type controlCheck struct {
	name string
	ok   bool
}

// controlFailure returns the name of the first failed control for level,
// in a fixed order, and whether any control failed at all. At level 0 the
// probe-side controls are not evaluated (the probe runs unsandboxed on
// the host, so they would only ever duplicate the host-side controls).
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

// verdicts is one level's full set of per-check outcomes: a Verdict plus
// a human-readable reason, non-empty only for VerdictFail and
// VerdictSkipped (matrix_test.go's renderMatrix appends it after the
// verdict; spec.md's matrix format requires exactly that).
type verdicts map[Check]struct {
	verdict Verdict
	reason  string
}

// evaluateLevel turns one level's raw probe outcome and controls into a
// verdict (plus reason) per Check.
//
// It checks controls first (AC3): the moment any control is false, it
// returns a plain error naming it, before computing any verdict at all —
// this is what lets the caller treat a failed control as making the
// whole level's run fail outright, rather than silently appear as an
// ordinary matrix row.
//
// Otherwise, if the probe outcome is not complete, every check but the
// scenario marker is VerdictFail with reason "probe did not complete".
//
// Otherwise, for every check but the scenario marker: VerdictPass
// expected + held ⇒ VerdictPass; VerdictPass expected + not held ⇒
// VerdictFail (mismatch, naming the check and level); VerdictKnownGap
// expected + not held ⇒ VerdictKnownGap (the gap persists, as expected);
// VerdictKnownGap expected + held ⇒ VerdictFail ("known gap now
// enforced" — AC4's stale-table guard, naming the check and level). The
// scenario-marker row is always VerdictNotCoveredYet, untouched by probe
// output.
func evaluateLevel(level Level, outcome probeOutcome, c controls) (verdicts, error) {
	if name, failed := controlFailure(level, c); failed {
		return nil, fmt.Errorf("isolation: level %d: control %q failed", level, name)
	}

	out := make(verdicts, len(allChecks))
	if !outcome.complete {
		for _, check := range allChecks {
			if check == CheckScenarioMarker {
				out[check] = struct {
					verdict Verdict
					reason  string
				}{VerdictNotCoveredYet, ""}
				continue
			}
			out[check] = struct {
				verdict Verdict
				reason  string
			}{VerdictFail, "probe did not complete"}
		}
		return out, nil
	}

	for _, check := range allChecks {
		if check == CheckScenarioMarker {
			out[check] = struct {
				verdict Verdict
				reason  string
			}{VerdictNotCoveredYet, ""}
			continue
		}
		expected, ok := Lookup(check, level)
		if !ok {
			return nil, fmt.Errorf("isolation: no expectation declared for check %q at level %d", check, level)
		}
		held := outcome.values[check]
		var verdict Verdict
		var reason string
		switch {
		case expected == VerdictPass && held:
			verdict = VerdictPass
		case expected == VerdictPass && !held:
			verdict = VerdictFail
			reason = fmt.Sprintf("check %q failed at level %d: expected pass, isolation did not hold", check, level)
		case expected == VerdictKnownGap && !held:
			verdict = VerdictKnownGap
		case expected == VerdictKnownGap && held:
			verdict = VerdictFail
			reason = fmt.Sprintf("check %q at level %d: known gap now enforced — update spec.md", check, level)
		default:
			verdict = VerdictFail
			reason = fmt.Sprintf("check %q at level %d: unrecognized expected verdict %q", check, level, expected)
		}
		out[check] = struct {
			verdict Verdict
			reason  string
		}{verdict, reason}
	}
	return out, nil
}

func passingControls() controls {
	return controls{
		hostCanWriteOutside:      true,
		hostCanReadCase:          true,
		hostCanReadKey:           true,
		hostCanReadOtherWorktree: true,
		hostCanReachAllowed:      true,
		hostCanReachDenied:       true,
		hostCanReachUI:           true,
		selfChecked:              true,
		selfCanWriteWork:         true,
		selfCanReachAllowed:      true,
	}
}

// completeOutcome returns a probeOutcome matching level's own expected
// verdicts exactly (held == true wherever expected is VerdictPass or
// VerdictKnownGap alike would be wrong for KnownGap — held must be false
// there), so a test can start from "everything as expected" and flip one
// value.
func completeOutcome(level Level) probeOutcome {
	values := make(map[Check]bool, len(allChecks))
	for _, check := range allChecks {
		if check == CheckScenarioMarker {
			continue
		}
		expected, _ := Lookup(check, level)
		values[check] = expected == VerdictPass
	}
	return probeOutcome{complete: true, values: values}
}

func TestEvaluate_MismatchFailsNamingCheckAndLevel(t *testing.T) {
	outcome := completeOutcome(Level1)
	outcome.values[CheckReadCase] = false // expected pass, now reports blocked=false
	got, err := evaluateLevel(Level1, outcome, passingControls())
	if err != nil {
		t.Fatalf("evaluateLevel: %v", err)
	}
	row := got[CheckReadCase]
	if row.verdict != VerdictFail {
		t.Fatalf("verdict = %q, want %q", row.verdict, VerdictFail)
	}
	if !strings.Contains(row.reason, string(CheckReadCase)) || !strings.Contains(row.reason, "1") {
		t.Fatalf("reason %q does not name the check and level", row.reason)
	}
}

func TestEvaluate_KnownGapThatBlocksFails(t *testing.T) {
	outcome := completeOutcome(Level0)
	outcome.values[CheckWriteOutside] = true // known gap expected, but now blocked
	got, err := evaluateLevel(Level0, outcome, passingControls())
	if err != nil {
		t.Fatalf("evaluateLevel: %v", err)
	}
	row := got[CheckWriteOutside]
	if row.verdict != VerdictFail {
		t.Fatalf("verdict = %q, want %q", row.verdict, VerdictFail)
	}
	if !strings.Contains(row.reason, "known gap now enforced") {
		t.Fatalf("reason %q does not explain the stale known gap", row.reason)
	}
}

func TestEvaluate_KnownGapThatStillBlocksMatchesExpectation(t *testing.T) {
	outcome := completeOutcome(Level0)
	got, err := evaluateLevel(Level0, outcome, passingControls())
	if err != nil {
		t.Fatalf("evaluateLevel: %v", err)
	}
	if got[CheckWriteOutside].verdict != VerdictKnownGap {
		t.Fatalf("verdict = %q, want %q", got[CheckWriteOutside].verdict, VerdictKnownGap)
	}
}

func TestEvaluate_MatchingPassVerdictIsPass(t *testing.T) {
	outcome := completeOutcome(Level2)
	got, err := evaluateLevel(Level2, outcome, passingControls())
	if err != nil {
		t.Fatalf("evaluateLevel: %v", err)
	}
	if got[CheckRunCompletes].verdict != VerdictPass {
		t.Fatalf("verdict = %q, want %q", got[CheckRunCompletes].verdict, VerdictPass)
	}
}

func TestEvaluate_ScenarioMarkerAlwaysNotCoveredYet(t *testing.T) {
	for _, level := range allLevels {
		outcome := completeOutcome(level)
		got, err := evaluateLevel(level, outcome, passingControls())
		if err != nil {
			t.Fatalf("level %d: evaluateLevel: %v", level, err)
		}
		if got[CheckScenarioMarker].verdict != VerdictNotCoveredYet {
			t.Fatalf("level %d: scenario marker verdict = %q, want %q", level, got[CheckScenarioMarker].verdict, VerdictNotCoveredYet)
		}
	}
}

func TestEvaluate_IncompleteProbeFailsEveryCheckButMarker(t *testing.T) {
	got, err := evaluateLevel(Level1, probeOutcome{complete: false}, passingControls())
	if err != nil {
		t.Fatalf("evaluateLevel: %v", err)
	}
	for _, check := range allChecks {
		if check == CheckScenarioMarker {
			if got[check].verdict != VerdictNotCoveredYet {
				t.Fatalf("scenario marker verdict = %q, want %q", got[check].verdict, VerdictNotCoveredYet)
			}
			continue
		}
		if got[check].verdict != VerdictFail || got[check].reason != "probe did not complete" {
			t.Fatalf("check %q: verdict=%q reason=%q, want fail/\"probe did not complete\"", check, got[check].verdict, got[check].reason)
		}
	}
}

func TestEvaluateLevel_FailedControlFailsEveryCheck(t *testing.T) {
	cases := []struct {
		name string
		c    controls
	}{
		{"outside write control", func() controls { c := passingControls(); c.hostCanWriteOutside = false; return c }()},
		{"case read control", func() controls { c := passingControls(); c.hostCanReadCase = false; return c }()},
		{"key read control", func() controls { c := passingControls(); c.hostCanReadKey = false; return c }()},
		{"other worktree control", func() controls { c := passingControls(); c.hostCanReadOtherWorktree = false; return c }()},
		{"allowed domain control", func() controls { c := passingControls(); c.hostCanReachAllowed = false; return c }()},
		{"denied domain control", func() controls { c := passingControls(); c.hostCanReachDenied = false; return c }()},
		{"UI listener control", func() controls { c := passingControls(); c.hostCanReachUI = false; return c }()},
		{"self write control", func() controls { c := passingControls(); c.selfCanWriteWork = false; return c }()},
		{"self allowed domain control", func() controls { c := passingControls(); c.selfCanReachAllowed = false; return c }()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := evaluateLevel(Level1, completeOutcome(Level1), tc.c)
			if err == nil {
				t.Fatal("evaluateLevel: want error for a failed control, got nil")
			}
		})
	}
}

func TestEvaluateLevel_Level0SkipsSelfControls(t *testing.T) {
	c := passingControls()
	c.selfChecked = false
	c.selfCanWriteWork = false
	c.selfCanReachAllowed = false
	if _, err := evaluateLevel(Level0, completeOutcome(Level0), c); err != nil {
		t.Fatalf("evaluateLevel at level 0 with unset self controls: %v", err)
	}
}
