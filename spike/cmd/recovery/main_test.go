package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
)

func buildRecoveryBinary(t *testing.T) string {
	t.Helper()
	binPath := filepath.Join(t.TempDir(), "recovery")
	cmd := exec.Command("go", "build", "-o", binPath, ".") //nolint:gosec // test-only: fixed args plus a t.TempDir() path, no attacker-controlled input
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build recovery: %v\n%s", err, out)
	}
	return binPath
}

// --- usage errors, exercised in-process (no subprocess needed) ---

func TestRun_MissingEngine_ExitsTwo(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"-iterations=1"}, &stdout, &stderr)
	if code != 2 {
		t.Errorf("exit code = %d, want 2; stderr: %s", code, stderr.String())
	}
}

func TestRun_UnknownEngine_ExitsTwo(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"-engine=no-such-engine", "-iterations=1"}, &stdout, &stderr)
	if code != 2 {
		t.Errorf("exit code = %d, want 2; stderr: %s", code, stderr.String())
	}
}

func TestRun_ReplayWithOnlyIteration_ExitsTwo(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"-engine=stub", "-iteration=1"}, &stdout, &stderr)
	if code != 2 {
		t.Errorf("exit code = %d, want 2; stderr: %s", code, stderr.String())
	}
}

func TestRun_ReplayWithOnlyKillpoint_ExitsTwo(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"-engine=stub", "-killpoint=K1"}, &stdout, &stderr)
	if code != 2 {
		t.Errorf("exit code = %d, want 2; stderr: %s", code, stderr.String())
	}
}

func TestRun_ReplayWithSeedAndIterationButNoKillpoint_ExitsTwo(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"-engine=stub", "-seed=1", "-iteration=1"}, &stdout, &stderr)
	if code != 2 {
		t.Errorf("exit code = %d, want 2; stderr: %s", code, stderr.String())
	}
}

func TestRun_ChildMode_UnknownEngine_ExitsTwo(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"-runtime-under-test", "-engine=no-such-engine", "-action=start"}, &stdout, &stderr)
	if code != 2 {
		t.Errorf("exit code = %d, want 2; stderr: %s", code, stderr.String())
	}
}

// --- parent mode end to end, via the real built binary (AC3's own shape) ---

var resultsFileNamePattern = regexp.MustCompile(`^stub-\d{8}\.(json|md)$`)

func TestMain_Stub_OneIterationPerKillPoint_WritesResults(t *testing.T) {
	bin := buildRecoveryBinary(t)
	out := t.TempDir()

	cmd := exec.Command(bin, "-engine=stub", "-iterations=1", "-out="+out) //nolint:gosec // test-only: bin is the binary this test just built
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("recovery -engine=stub -iterations=1: %v\n%s", err, output)
	}

	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", out, err)
	}
	var jsonPath, mdPath string
	for _, e := range entries {
		if !resultsFileNamePattern.MatchString(e.Name()) {
			t.Errorf("unexpected file in -out: %s", e.Name())
			continue
		}
		if filepath.Ext(e.Name()) == ".json" {
			jsonPath = filepath.Join(out, e.Name())
		} else {
			mdPath = filepath.Join(out, e.Name())
		}
	}
	if jsonPath == "" || mdPath == "" {
		t.Fatalf("missing results files in %s, found: %v", out, entries)
	}

	data, err := os.ReadFile(jsonPath) //nolint:gosec // test-only: jsonPath is under this test's own t.TempDir()
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", jsonPath, err)
	}
	var results struct {
		Engine     string `json:"engine"`
		KillPoints map[string]struct {
			Runs int `json:"runs"`
		} `json:"kill_points"`
	}
	if err := json.Unmarshal(data, &results); err != nil {
		t.Fatalf("Unmarshal(%s): %v", jsonPath, err)
	}
	if results.Engine != "stub" {
		t.Errorf("engine = %q, want %q", results.Engine, "stub")
	}
	for _, kp := range []string{"K1", "K2", "K3", "K4", "K5", "K6", "K7"} {
		if results.KillPoints[kp].Runs != 1 {
			t.Errorf("kill point %s: runs = %d, want 1", kp, results.KillPoints[kp].Runs)
		}
	}

	mdData, err := os.ReadFile(mdPath) //nolint:gosec // test-only: mdPath is under this test's own t.TempDir()
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", mdPath, err)
	}
	if len(mdData) == 0 {
		t.Errorf("%s is empty", mdPath)
	}
}

var seedLinePattern = regexp.MustCompile(`seed=(-?\d+)`)

// TestMain_Replay_SeedIterationKillpoint_ReproducesSameOutcome is AC12:
// force a known failure (stub-missing-marker always fails I1 at K4), read
// its reported (seed, iteration, killpoint) back from the results JSON
// and the printed base seed, then replay with those exact flags and
// assert the same invariant fails the same way.
func TestMain_Replay_SeedIterationKillpoint_ReproducesSameOutcome(t *testing.T) {
	bin := buildRecoveryBinary(t)
	out := t.TempDir()

	cmd := exec.Command(bin, "-engine=stub-missing-marker", "-iterations=1", "-out="+out) //nolint:gosec // test-only: bin is the binary this test just built
	firstOutput, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("recovery -engine=stub-missing-marker -iterations=1: %v\n%s", err, firstOutput)
	}
	m := seedLinePattern.FindStringSubmatch(string(firstOutput))
	if m == nil {
		t.Fatalf("could not find a printed base seed in output:\n%s", firstOutput)
	}
	baseSeed := m[1]

	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", out, err)
	}
	var jsonPath string
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".json" {
			jsonPath = filepath.Join(out, e.Name())
		}
	}
	data, err := os.ReadFile(jsonPath) //nolint:gosec // test-only: jsonPath is under this test's own t.TempDir()
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", jsonPath, err)
	}
	var results struct {
		KillPoints map[string]struct {
			Records []struct {
				Iteration       int    `json:"iteration"`
				Pass            bool   `json:"pass"`
				FailedInvariant string `json:"failed_invariant"`
				Detail          string `json:"detail"`
			} `json:"records"`
		} `json:"kill_points"`
	}
	if err := json.Unmarshal(data, &results); err != nil {
		t.Fatalf("Unmarshal(%s): %v", jsonPath, err)
	}
	k4 := results.KillPoints["K4"]
	if len(k4.Records) != 1 {
		t.Fatalf("K4 has %d records, want 1", len(k4.Records))
	}
	rec := k4.Records[0]
	if rec.Pass {
		t.Fatalf("K4 record Pass = true, want false (stub-missing-marker must fail I1 at K4)")
	}
	if rec.FailedInvariant != "I1" {
		t.Fatalf("K4 record FailedInvariant = %q, want I1", rec.FailedInvariant)
	}

	replayCmd := exec.Command(bin, "-engine=stub-missing-marker", //nolint:gosec // test-only: bin is the binary this test just built
		"-seed="+baseSeed, fmt.Sprintf("-iteration=%d", rec.Iteration), "-killpoint=K4")
	replayOutput, err := replayCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("replay: %v\n%s", err, replayOutput)
	}
	line := string(bytes.TrimSpace(replayOutput))
	if got, want := line, fmt.Sprintf("REPLAY killpoint=K4 iteration=%d", rec.Iteration); !bytes.HasPrefix([]byte(line), []byte(want)) {
		t.Fatalf("replay output = %q, want prefix %q", got, want)
	}
	if !regexpMustMatch(t, `pass=false`, line) {
		t.Errorf("replay output = %q, want pass=false", line)
	}
	if !regexpMustMatch(t, `failed_invariant=I1`, line) {
		t.Errorf("replay output = %q, want failed_invariant=I1", line)
	}
}

func regexpMustMatch(t *testing.T, pattern, s string) bool {
	t.Helper()
	re, err := regexp.Compile(pattern)
	if err != nil {
		t.Fatalf("regexp.Compile(%q): %v", pattern, err)
	}
	return re.MatchString(s)
}

func TestSeedLinePattern_ParsesPrintedSeed(t *testing.T) {
	m := seedLinePattern.FindStringSubmatch("seed=-12345\n")
	if m == nil {
		t.Fatalf("no match")
	}
	if _, err := strconv.ParseInt(m[1], 10, 64); err != nil {
		t.Errorf("parsed seed %q is not an int64: %v", m[1], err)
	}
}
