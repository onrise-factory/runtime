package isolation

import (
	"flag"
	"testing"
)

// requireLevelsFlag names the sandbox levels (comma-separated, from
// {0,1,2}) that must not be skipped. Empty (the default) means no
// requirement: a level whose backend is missing on this machine is
// simply skipped, with no failure, so `go test ./...` with no flag
// stays green on every developer machine and CI job. This flag is
// declared only here, in test/isolation's own binary, never passed to a
// bare `go test ./...`.
var requireLevelsFlag = flag.String("require-levels", "", "comma-separated sandbox levels (0, 1, 2) that must not be skipped")

// TestIsolation runs the same probe and sample factory at sandbox levels
// 0, 1 and 2, evaluates each level's result against the expectations
// table, and writes test/isolation/matrix.md once every level has been
// attempted — including when a level was skipped, or a check failed.
func TestIsolation(t *testing.T) {
	required, err := parseRequireLevels(*requireLevelsFlag)
	if err != nil {
		t.Fatalf("-require-levels: %v", err)
	}

	rowData := make(map[Check]*Row, len(allChecks))
	for _, check := range allChecks {
		rowData[check] = &Row{Check: check, Cells: map[Level]Verdict{}, Reasons: map[Level]string{}}
	}
	skipped := make(map[Level]string)

	for _, level := range allLevels {
		ok, reason := detectBackend(t, level, t.TempDir())
		if !ok {
			skipped[level] = reason
			for _, check := range allChecks {
				if check == CheckScenarioMarker {
					rowData[check].Cells[level] = VerdictNotCoveredYet
					continue
				}
				rowData[check].Cells[level] = VerdictSkipped
				rowData[check].Reasons[level] = reason
			}
			continue
		}

		outcome, c := runLevel(t, level)
		verdicts, err := evaluateLevel(level, outcome, c)
		if err != nil {
			// AC3, correction 5: a failed positive control is not a
			// t.Fatalf before the matrix. Every check at this level
			// becomes a fail row naming the failed control, the other
			// levels still run, and the matrix is still written; the
			// t.Errorf below is what makes the suite fail overall.
			t.Errorf("level %d: %v", level, err)
			for _, check := range allChecks {
				if check == CheckScenarioMarker {
					rowData[check].Cells[level] = VerdictNotCoveredYet
					continue
				}
				rowData[check].Cells[level] = VerdictFail
				rowData[check].Reasons[level] = err.Error()
			}
			continue
		}
		for _, check := range allChecks {
			v := verdicts[check]
			rowData[check].Cells[level] = v.verdict
			rowData[check].Reasons[level] = v.reason
		}
	}

	rows := make([]Row, 0, len(allChecks))
	for _, check := range allChecks {
		rows = append(rows, *rowData[check])
	}
	if err := writeMatrix("matrix.md", rows); err != nil {
		t.Fatalf("writeMatrix: %v", err)
	}

	// Strictly after the matrix write, so a required-but-skipped level
	// still leaves a complete matrix behind (AC6).
	if err := checkRequiredLevels(required, skipped); err != nil {
		t.Fatal(err)
	}

	// AC4: a result that differs from its expectation fails the suite
	// and names the check and level; a known gap that turns out to be
	// blocked also fails. One failing check never stops another from
	// being reported, since every level has already been evaluated by
	// this point.
	for _, check := range allChecks {
		for _, level := range allLevels {
			if rowData[check].Cells[level] == VerdictFail {
				t.Errorf("check %q at level %d: %s", check, level, rowData[check].Reasons[level])
			}
		}
	}
}
