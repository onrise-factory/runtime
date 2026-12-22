package isolation

import (
	"errors"
	"flag"
	"os"
	"strconv"
	"testing"
)

// requireLevelsFlag names the sandbox levels (comma-separated, from
// {0,1,2}) that must not be skipped. Empty (the default) means no
// requirement, so a bare `go test ./...` stays green wherever a
// backend's dependency happens to be missing.
var requireLevelsFlag = flag.String("require-levels", "", "comma-separated sandbox levels (0, 1, 2) that must not be skipped")

// newRowData starts one Row per Check, with the scenario marker's cells
// already "not covered yet" at every level: that row never changes
// regardless of how a level went.
func newRowData() map[Check]*Row {
	rowData := make(map[Check]*Row, len(allChecks))
	for _, check := range allChecks {
		rowData[check] = &Row{Check: check, Cells: map[Level]Verdict{}, Reasons: map[Level]string{}}
	}
	for _, level := range allLevels {
		rowData[CheckScenarioMarker].Cells[level] = VerdictNotCoveredYet
	}
	return rowData
}

// setLevel records the same verdict and reason for level across every
// check but the marker.
func setLevel(rowData map[Check]*Row, level Level, verdict Verdict, reason string) {
	for _, check := range nonMarkerChecks() {
		rowData[check].Cells[level] = verdict
		rowData[check].Reasons[level] = reason
	}
}

// runAndRecordLevel runs level via run and records its verdicts into
// rowData, or a fail row on any error, so one level's failure never
// stops the others or the matrix. It returns the error rather than
// calling t.Errorf itself, so a stub run can be tested directly
// without marking the calling test failed.
func runAndRecordLevel(t *testing.T, level Level, rowData map[Check]*Row, run func(*testing.T, Level) (probeOutcome, controls, error)) error {
	t.Helper()
	outcome, c, err := run(t, level)
	if err != nil {
		setLevel(rowData, level, VerdictFail, err.Error())
		return err
	}
	verdicts, err := evaluateLevel(level, outcome, c)
	if err != nil {
		setLevel(rowData, level, VerdictFail, err.Error())
		return err
	}
	for _, check := range nonMarkerChecks() {
		v := verdicts[check]
		rowData[check].Cells[level] = v.verdict
		rowData[check].Reasons[level] = v.reason
	}
	return nil
}

func TestRunAndRecordLevel_ErrorBecomesFailRowInsteadOfAborting(t *testing.T) {
	rowData := newRowData()
	stubErr := errors.New("pipe.Run: boom")
	stub := func(*testing.T, Level) (probeOutcome, controls, error) {
		return probeOutcome{}, controls{}, stubErr
	}

	err := runAndRecordLevel(t, Level1, rowData, stub)
	if !errors.Is(err, stubErr) {
		t.Fatalf("runAndRecordLevel: got error %v, want %v", err, stubErr)
	}
	for _, check := range nonMarkerChecks() {
		if v := rowData[check].Cells[Level1]; v != VerdictFail {
			t.Fatalf("check %q at level 1: cell = %v, want VerdictFail", check, v)
		}
		if got := rowData[check].Reasons[Level1]; got != stubErr.Error() {
			t.Fatalf("check %q at level 1: reason = %q, want %q", check, got, stubErr.Error())
		}
	}
	if v := rowData[CheckScenarioMarker].Cells[Level1]; v != VerdictNotCoveredYet {
		t.Fatalf("scenario marker row was changed: %v", v)
	}
}

// TestIsolation runs the same probe and sample factory at sandbox levels
// 0, 1 and 2, evaluates each level's result against the expectations
// table, and writes test/isolation/matrix.md once every level has been
// attempted — including when a level was skipped, or a check failed.
func TestIsolation(t *testing.T) {
	// All commits made by this test, including pipeline subprocess commits,
	// use the caller's Git settings except for signing.
	count := 0
	if value, ok := os.LookupEnv("GIT_CONFIG_COUNT"); ok {
		var err error
		count, err = strconv.Atoi(value)
		if err != nil || count < 0 {
			t.Fatalf("invalid GIT_CONFIG_COUNT %q", value)
		}
	}
	t.Setenv("GIT_CONFIG_KEY_"+strconv.Itoa(count), "commit.gpgsign")
	t.Setenv("GIT_CONFIG_VALUE_"+strconv.Itoa(count), "false")
	t.Setenv("GIT_CONFIG_COUNT", strconv.Itoa(count+1))

	required, err := parseRequireLevels(*requireLevelsFlag)
	if err != nil {
		t.Fatalf("-require-levels: %v", err)
	}

	rowData := newRowData()
	skipped := make(map[Level]string)

	for _, level := range allLevels {
		available, skip, reason := detectBackend(t, level, t.TempDir())
		if !available {
			if skip {
				skipped[level] = reason
				setLevel(rowData, level, VerdictSkipped, reason)
			} else {
				setLevel(rowData, level, VerdictFail, reason)
				t.Errorf("level %d: detectBackend: %s", level, reason)
			}
			continue
		}

		if err := runAndRecordLevel(t, level, rowData, runLevel); err != nil {
			t.Errorf("level %d: %v", level, err)
		}
	}

	rows := make([]Row, 0, len(allChecks))
	for _, check := range allChecks {
		rows = append(rows, *rowData[check])
	}
	if err := writeMatrix("matrix.md", rows); err != nil {
		t.Fatalf("writeMatrix: %v", err)
	}

	// Checked after the matrix write, so a required-but-skipped level
	// still leaves a complete matrix behind.
	if err := checkRequiredLevels(required, skipped); err != nil {
		t.Fatal(err)
	}

	for _, check := range nonMarkerChecks() {
		for _, level := range allLevels {
			if rowData[check].Cells[level] == VerdictFail {
				t.Errorf("check %q at level %d: %s", check, level, rowData[check].Reasons[level])
			}
		}
	}
}
