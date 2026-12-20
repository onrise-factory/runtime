package doctor

import (
	"context"
	"testing"
	"time"
)

// fixtureAllRespond installs fake binaries for every external tool
// the doctor shells out to, each responding immediately, and a fresh
// ONRISE_HOME so onrise_home and server resolve deterministically.
func fixtureAllRespond(t *testing.T) {
	t.Helper()
	t.Setenv("GITHUB_TOKEN", "x")
	t.Setenv("ONRISE_HOME", t.TempDir())
	installFakeTools(t, "git", "gh", "claude", "codex", "srt", "sbx", "node", "bwrap")
}

func checksByName(checks []Check) map[string]Check {
	m := make(map[string]Check, len(checks))
	for _, c := range checks {
		m[c.Name] = c
	}
	return m
}

func TestRun_ExitZeroWhenGitGitHubAndOneAgentCLIAreOK(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "x")
	t.Setenv("ONRISE_HOME", t.TempDir())
	installFakeTools(t, "git", "claude")

	report := Run(context.Background())

	if report.Exit != 0 {
		t.Fatalf("Exit = %d, want 0 (checks: %+v)", report.Exit, report.Checks)
	}
	by := checksByName(report.Checks)
	if by["codex"].Level != FAIL {
		t.Errorf("codex Level = %v, want FAIL (not installed)", by["codex"].Level)
	}
	if by["srt"].Level != WARN {
		t.Errorf("srt Level = %v, want WARN", by["srt"].Level)
	}
	if by["sbx"].Level != WARN {
		t.Errorf("sbx Level = %v, want WARN", by["sbx"].Level)
	}
	if by["onrise_home"].Level != FAIL {
		t.Errorf("onrise_home Level = %v, want FAIL (home not created), yet exit must stay 0", by["onrise_home"].Level)
	}
}

func TestComputeExit(t *testing.T) {
	base := func() []Check {
		return []Check{
			{Name: "git", Level: OK},
			{Name: "github", Level: OK},
			{Name: "claude", Level: OK},
			{Name: "codex", Level: FAIL},
			{Name: "srt", Level: WARN},
			{Name: "sbx", Level: WARN},
			{Name: "onrise_home", Level: FAIL},
			{Name: "server", Level: OK},
		}
	}

	tests := []struct {
		name     string
		mutate   func([]Check) []Check
		wantExit int
	}{
		{"all gates ok, exit 0", func(c []Check) []Check { return c }, 0},
		{"git fails", func(c []Check) []Check { c[0].Level = FAIL; return c }, 1},
		{"github fails", func(c []Check) []Check { c[1].Level = FAIL; return c }, 1},
		{"both agent CLIs fail", func(c []Check) []Check { c[2].Level = FAIL; c[3].Level = FAIL; return c }, 1},
		{"codex ok instead of claude", func(c []Check) []Check { c[2].Level = FAIL; c[3].Level = OK; return c }, 0},
		{"srt/sbx/server/onrise_home failing changes nothing", func(c []Check) []Check {
			c[4].Level = FAIL
			c[5].Level = FAIL
			c[6].Level = OK
			c[7].Level = WARN
			return c
		}, 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checks := tt.mutate(base())
			if got := computeExit(checks); got != tt.wantExit {
				t.Errorf("computeExit = %d, want %d (checks: %+v)", got, tt.wantExit, checks)
			}
		})
	}
}

func TestRun_TimesOutSlowCheckAroundThreeSeconds(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		// sleep runs as a forked child of the script's own shell
		// process: a real-world wrapper CLI (e.g. a node/npm shim)
		// behaves the same way, so the timeout must reach the whole
		// process tree, not just the script's own process.
		{"forked child", "sleep 10\n"},
		// exec replaces the script's own process outright, so this
		// case would already pass even without process-group killing.
		{"exec replaces process", "exec sleep 10\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			installFakeBinary(t, "git", tt.body)

			start := time.Now()
			check := checkGit(context.Background())
			elapsed := time.Since(start)

			if elapsed < 2*time.Second || elapsed > 4*time.Second {
				t.Errorf("elapsed = %v, want roughly 3s", elapsed)
			}
			if check.Level == OK {
				t.Errorf("Level = OK, want a timeout to produce a non-OK result")
			}
		})
	}
}

func TestRun_FinishesUnderFiveSecondsWhenAllRespond(t *testing.T) {
	fixtureAllRespond(t)

	start := time.Now()
	Run(context.Background())
	elapsed := time.Since(start)

	if elapsed >= 5*time.Second {
		t.Errorf("elapsed = %v, want under 5s", elapsed)
	}
}
