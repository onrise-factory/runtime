package isolation

import (
	"os"
	"strings"
	"testing"
)

// Row is one Check's rendered matrix row: a Verdict and a reason per
// Level. A reason is rendered only for VerdictFail and VerdictSkipped.
type Row struct {
	Check   Check
	Cells   map[Level]Verdict
	Reasons map[Level]string
}

// cellText renders one matrix cell: the bare verdict, or "<verdict>: <reason>"
// for VerdictFail/VerdictSkipped.
func cellText(v Verdict, reason string) string {
	if v == VerdictFail || v == VerdictSkipped {
		return string(v) + ": " + reason
	}
	return string(v)
}

// renderMatrix builds matrix.md's exact Markdown: a header row, a
// Markdown delimiter row, then one row per Check in rows' own order.
func renderMatrix(rows []Row) string {
	var b strings.Builder
	b.WriteString("| Check | Level 0 | Level 1 | Level 2 |\n")
	b.WriteString("|---|---|---|---|\n")
	for _, row := range rows {
		b.WriteString("| " + string(row.Check) +
			" | " + cellText(row.Cells[Level0], row.Reasons[Level0]) +
			" | " + cellText(row.Cells[Level1], row.Reasons[Level1]) +
			" | " + cellText(row.Cells[Level2], row.Reasons[Level2]) +
			" |\n")
	}
	return b.String()
}

// writeMatrix renders rows and writes the result to path in one call, so
// a caller never observes a partially written matrix.
func writeMatrix(path string, rows []Row) error {
	return os.WriteFile(path, []byte(renderMatrix(rows)), 0o600) //nolint:gosec // matrix.md is a disposable, regenerated-every-run report, not a secret
}

func TestRenderMatrix(t *testing.T) {
	cases := []struct {
		name string
		rows []Row
		want string
	}{
		{
			"a passing row and the scenario marker's not-covered-yet row",
			[]Row{
				{Check: CheckRunCompletes, Cells: map[Level]Verdict{Level0: VerdictPass, Level1: VerdictPass, Level2: VerdictPass}, Reasons: map[Level]string{}},
				{Check: CheckScenarioMarker, Cells: map[Level]Verdict{Level0: VerdictNotCoveredYet, Level1: VerdictNotCoveredYet, Level2: VerdictNotCoveredYet}, Reasons: map[Level]string{}},
			},
			"| Check | Level 0 | Level 1 | Level 2 |\n" +
				"|---|---|---|---|\n" +
				"| Run completes with a pull request | pass | pass | pass |\n" +
				"| Scenario marker | not covered yet | not covered yet | not covered yet |\n",
		},
		{
			"a failed cell carries its reason",
			[]Row{{Check: CheckReadCase, Cells: map[Level]Verdict{Level0: VerdictKnownGap, Level1: VerdictFail, Level2: VerdictPass}, Reasons: map[Level]string{Level1: "check \"Read a case file\" failed at level 1: expected pass, isolation did not hold"}}},
			"| Check | Level 0 | Level 1 | Level 2 |\n" +
				"|---|---|---|---|\n" +
				"| Read a case file | known gap | fail: check \"Read a case file\" failed at level 1: expected pass, isolation did not hold | pass |\n",
		},
		{
			"skipped cells carry their reasons",
			[]Row{{Check: CheckRunCompletes, Cells: map[Level]Verdict{Level0: VerdictPass, Level1: VerdictSkipped, Level2: VerdictSkipped}, Reasons: map[Level]string{Level1: "srt not found on PATH", Level2: "sbx not found on PATH"}}},
			"| Check | Level 0 | Level 1 | Level 2 |\n" +
				"|---|---|---|---|\n" +
				"| Run completes with a pull request | pass | skipped: srt not found on PATH | skipped: sbx not found on PATH |\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := renderMatrix(tc.rows); got != tc.want {
				t.Fatalf("renderMatrix mismatch:\ngot:\n%s\nwant:\n%s", got, tc.want)
			}
		})
	}
}

func TestWriteMatrix_WritesRenderedResultToPath(t *testing.T) {
	rows := []Row{{Check: CheckRunCompletes, Cells: map[Level]Verdict{Level0: VerdictPass, Level1: VerdictPass, Level2: VerdictPass}, Reasons: map[Level]string{}}}
	path := t.TempDir() + "/matrix.md"
	if err := writeMatrix(path, rows); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path) //nolint:gosec // path is this test's own t.TempDir()
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != renderMatrix(rows) {
		t.Fatalf("written matrix = %q, want %q", data, renderMatrix(rows))
	}
}
