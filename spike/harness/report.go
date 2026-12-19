package harness

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// Results is one engine's full recovery-matrix run: every kill point's
// records, in the schema verification.md's "CLI contract for black-box
// tests" section pins (field names, nesting, per-record keys) — a later
// change to this schema needs its own PR, same as the CLI flags it is
// written alongside.
type Results struct {
	Engine        string                     `json:"engine"`
	EngineVersion string                     `json:"engine_version"`
	Commit        string                     `json:"commit"`
	Seed          int64                      `json:"seed"`
	Iterations    int                        `json:"iterations"`
	KillPoints    map[string]KillPointResult `json:"kill_points"`
}

// KillPointResult is one kill point's aggregate pass/fail counts and its
// per-iteration records.
type KillPointResult struct {
	Runs     int         `json:"runs"`
	Passes   int         `json:"passes"`
	Failures int         `json:"failures"`
	Records  []RunRecord `json:"records"`
}

// RunRecord is one iteration's outcome at one kill point. InvariantResults
// always carries all five keys ("I1".."I5"), even when Pass is true, so
// AC3's "explicit result for each of I1-I5" holds for every run, not just
// failing ones.
type RunRecord struct {
	Iteration        int             `json:"iteration"`
	Seed             int64           `json:"seed"`
	Pass             bool            `json:"pass"`
	FailedInvariant  string          `json:"failed_invariant,omitempty"`
	Detail           string          `json:"detail,omitempty"`
	Restarted        bool            `json:"restarted"`
	RestartLatencyMS int64           `json:"restart_latency_ms"`
	InvariantResults map[string]bool `json:"invariant_results"`
}

// killPointOrder is the fixed K1..K7 order the Markdown report and
// harness.Run both use, independent of KillPoints' map iteration order.
var killPointOrder = []string{"K1", "K2", "K3", "K4", "K5", "K6", "K7"}

// WriteJSON writes r as indented JSON to path, mode 0o644: a committed,
// reviewer-readable results file, not state under ONRISE_HOME.
func (r *Results) WriteJSON(path string) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644) //nolint:gosec // results files are committed, reviewer-readable artifacts, not secrets
}

// Markdown renders one table per kill point (K1..K7, skipping any with no
// records), generated from r itself — never hand-written — so its numbers
// can only ever match the JSON it was built from.
func (r *Results) Markdown() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Recovery results: %s\n\n", r.Engine)
	fmt.Fprintf(&b, "Engine version: %s · Commit: %s · Seed: %d · Iterations: %d\n\n", r.EngineVersion, r.Commit, r.Seed, r.Iterations)

	for _, kp := range killPointOrder {
		kpr, ok := r.KillPoints[kp]
		if !ok {
			continue
		}
		fmt.Fprintf(&b, "## %s\n\n", kp)
		fmt.Fprintf(&b, "Runs: %d · Passes: %d · Failures: %d\n\n", kpr.Runs, kpr.Passes, kpr.Failures)
		b.WriteString("| Iteration | Seed | Pass | Failed Invariant | Detail | Restart Latency (ms) |\n")
		b.WriteString("|---|---|---|---|---|---|\n")
		for _, rec := range kpr.Records {
			fmt.Fprintf(&b, "| %d | %d | %v | %s | %s | %d |\n",
				rec.Iteration, rec.Seed, rec.Pass, rec.FailedInvariant, rec.Detail, rec.RestartLatencyMS)
		}
		b.WriteString("\n")
	}
	return b.String()
}
