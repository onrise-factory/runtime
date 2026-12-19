package harness

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func fixtureResults() *Results {
	return &Results{
		Engine:        "stub",
		EngineVersion: "stub",
		Commit:        "deadbeef",
		Seed:          42,
		Iterations:    2,
		KillPoints: map[string]KillPointResult{
			"K1": {
				Runs: 2, Passes: 1, Failures: 1,
				Records: []RunRecord{
					{
						Iteration: 1, Seed: 101, Pass: true,
						Restarted: true, RestartLatencyMS: 12,
						InvariantResults: map[string]bool{"I1": true, "I2": true, "I3": true, "I4": true, "I5": true},
					},
					{
						Iteration: 2, Seed: 102, Pass: false,
						FailedInvariant: "I1", Detail: "marker reused",
						Restarted: true, RestartLatencyMS: 34,
						InvariantResults: map[string]bool{"I1": false, "I2": true, "I3": true, "I4": true, "I5": true},
					},
				},
			},
			"K4": {
				Runs: 1, Passes: 1, Failures: 0,
				Records: []RunRecord{
					{
						Iteration: 1, Seed: 201, Pass: true,
						Restarted: true, RestartLatencyMS: 7,
						InvariantResults: map[string]bool{"I1": true, "I2": true, "I3": true, "I4": true, "I5": true},
					},
				},
			},
		},
	}
}

func TestResults_WriteJSON_ThenReadBack_RoundTrips(t *testing.T) {
	want := fixtureResults()
	path := filepath.Join(t.TempDir(), "results.json")

	if err := want.WriteJSON(path); err != nil {
		t.Fatalf("WriteJSON: %v", err)
	}

	data, err := os.ReadFile(path) //nolint:gosec // test-only: path is this test's own t.TempDir()
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	var got Results
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if !reflect.DeepEqual(&got, want) {
		t.Errorf("round trip mismatch:\n got=%+v\nwant=%+v", got, want)
	}
}

func TestResults_WriteJSON_UsesDocumentedFieldNames(t *testing.T) {
	want := fixtureResults()
	path := filepath.Join(t.TempDir(), "results.json")
	if err := want.WriteJSON(path); err != nil {
		t.Fatalf("WriteJSON: %v", err)
	}
	data, err := os.ReadFile(path) //nolint:gosec // test-only
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	for _, field := range []string{"engine", "engine_version", "commit", "seed", "iterations", "kill_points"} {
		if _, ok := raw[field]; !ok {
			t.Errorf("results JSON missing top-level field %q", field)
		}
	}
	kp, ok := raw["kill_points"].(map[string]any)
	if !ok {
		t.Fatalf("kill_points is not an object: %T", raw["kill_points"])
	}
	k1, ok := kp["K1"].(map[string]any)
	if !ok {
		t.Fatalf("kill_points.K1 is not an object: %T", kp["K1"])
	}
	for _, field := range []string{"runs", "passes", "failures", "records"} {
		if _, ok := k1[field]; !ok {
			t.Errorf("kill_points.K1 missing field %q", field)
		}
	}
	records, ok := k1["records"].([]any)
	if !ok || len(records) == 0 {
		t.Fatalf("kill_points.K1.records is not a non-empty array: %T", k1["records"])
	}
	rec, ok := records[1].(map[string]any)
	if !ok {
		t.Fatalf("record is not an object: %T", records[1])
	}
	for _, field := range []string{"iteration", "seed", "pass", "failed_invariant", "detail", "restarted", "restart_latency_ms", "invariant_results"} {
		if _, ok := rec[field]; !ok {
			t.Errorf("record missing field %q", field)
		}
	}
	invResults, ok := rec["invariant_results"].(map[string]any)
	if !ok {
		t.Fatalf("invariant_results is not an object: %T", rec["invariant_results"])
	}
	for _, inv := range []string{"I1", "I2", "I3", "I4", "I5"} {
		if _, ok := invResults[inv]; !ok {
			t.Errorf("invariant_results missing key %q", inv)
		}
	}
}

var markdownRowPattern = regexp.MustCompile(`^\|\s*(\d+)\s*\|\s*(-?\d+)\s*\|\s*(true|false)\s*\|\s*([^|]*?)\s*\|\s*([^|]*?)\s*\|\s*(-?\d+)\s*\|$`)

func TestMarkdown_NumbersMatchJSON(t *testing.T) {
	results := fixtureResults()
	md := results.Markdown()

	gotRows := map[string][][]string{}
	currentKP := ""
	for _, line := range strings.Split(md, "\n") {
		if strings.HasPrefix(line, "## ") {
			currentKP = strings.TrimSpace(strings.TrimPrefix(line, "## "))
			continue
		}
		m := markdownRowPattern.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		gotRows[currentKP] = append(gotRows[currentKP], m[1:])
	}

	for kp, kpr := range results.KillPoints {
		rows, ok := gotRows[kp]
		if !ok {
			t.Fatalf("Markdown has no table for kill point %s", kp)
		}
		if len(rows) != len(kpr.Records) {
			t.Fatalf("kill point %s: Markdown has %d rows, JSON has %d records", kp, len(rows), len(kpr.Records))
		}
		for i, rec := range kpr.Records {
			row := rows[i]
			iteration, _ := strconv.Atoi(row[0])
			seed, _ := strconv.ParseInt(row[1], 10, 64)
			pass := row[2] == "true"
			failedInvariant := row[3]
			detail := row[4]
			latency, _ := strconv.ParseInt(row[5], 10, 64)

			if iteration != rec.Iteration {
				t.Errorf("%s row %d: iteration = %d, want %d", kp, i, iteration, rec.Iteration)
			}
			if seed != rec.Seed {
				t.Errorf("%s row %d: seed = %d, want %d", kp, i, seed, rec.Seed)
			}
			if pass != rec.Pass {
				t.Errorf("%s row %d: pass = %v, want %v", kp, i, pass, rec.Pass)
			}
			if failedInvariant != rec.FailedInvariant {
				t.Errorf("%s row %d: failed invariant = %q, want %q", kp, i, failedInvariant, rec.FailedInvariant)
			}
			if detail != rec.Detail {
				t.Errorf("%s row %d: detail = %q, want %q", kp, i, detail, rec.Detail)
			}
			if latency != rec.RestartLatencyMS {
				t.Errorf("%s row %d: restart latency = %d, want %d", kp, i, latency, rec.RestartLatencyMS)
			}
			if rec.Pass && (failedInvariant != "" || detail != "") {
				t.Errorf("%s row %d: pass=true but failed invariant/detail not empty: %q/%q", kp, i, failedInvariant, detail)
			}
		}
	}
}

func TestMarkdown_OrdersTablesByKillPoint(t *testing.T) {
	results := fixtureResults()
	md := results.Markdown()
	k1Idx := strings.Index(md, "## K1")
	k4Idx := strings.Index(md, "## K4")
	if k1Idx < 0 || k4Idx < 0 {
		t.Fatalf("Markdown missing a K1 or K4 heading:\n%s", md)
	}
	if k1Idx > k4Idx {
		t.Errorf("Markdown orders K4 before K1, want kill-point order")
	}
}
