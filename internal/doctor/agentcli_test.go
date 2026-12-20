package doctor

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"
)

func fakeStatusBinary(t *testing.T, name string, statusExit int) {
	t.Helper()
	installFakeBinary(t, name, `if [ "$1" = "--version" ]; then
  echo "`+name+` version 1.2.3"
  exit 0
fi
exit `+strconv.Itoa(statusExit)+`
`)
}

func TestCheckAgentCLI(t *testing.T) {
	tests := []struct {
		name             string
		cli              agentCLI
		setup            func(t *testing.T)
		wantLevel        Level
		wantHint         bool
		wantDetailHas    string
		wantDetailNotHas string
	}{
		{
			name:      "installed and logged in",
			cli:       claudeCLI,
			setup:     func(t *testing.T) { fakeStatusBinary(t, "claude", 0) },
			wantLevel: OK,
		},
		{
			name:      "missing required CLI fails",
			cli:       claudeCLI,
			setup:     func(t *testing.T) { emptyPath(t) },
			wantLevel: FAIL,
			wantHint:  true,
		},
		{
			name:      "missing optional CLI warns, never fails",
			cli:       sbxCLI,
			setup:     func(t *testing.T) { emptyPath(t) },
			wantLevel: WARN,
			wantHint:  true,
		},
		{
			name:      "installed, status subcommand fails",
			cli:       codexCLI,
			setup:     func(t *testing.T) { fakeStatusBinary(t, "codex", 1) },
			wantLevel: FAIL,
			wantHint:  true,
		},
		{
			name:          "installed, no status command",
			cli:           sbxCLI,
			setup:         func(t *testing.T) { installFakeBinary(t, "sbx", "echo 'sbx version 1.0.0'\nexit 0\n") },
			wantLevel:     WARN,
			wantHint:      true,
			wantDetailHas: "login cannot be verified without running the CLI",
		},
		{
			name:          "installed but --version fails is still installed, not missing",
			cli:           sbxCLI,
			setup:         func(t *testing.T) { installFakeBinary(t, "sbx", "exit 1\n") },
			wantLevel:     WARN,
			wantHint:      true,
			wantDetailHas: "login cannot be verified without running the CLI",
		},
		{
			name:             "required CLI installed but --version fails is reported as a version failure, not missing",
			cli:              claudeCLI,
			setup:            func(t *testing.T) { installFakeBinary(t, "claude", "exit 1\n") },
			wantLevel:        FAIL,
			wantHint:         true,
			wantDetailHas:    "version check failed",
			wantDetailNotHas: "not found",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.setup(t)

			check := checkAgentCLI(context.Background(), tt.cli)

			if check.Level != tt.wantLevel {
				t.Errorf("Level = %v, want %v (detail: %s)", check.Level, tt.wantLevel, check.Detail)
			}
			if tt.wantHint && check.Detail == "" {
				t.Error("Detail = empty, want a fix hint")
			}
			if tt.wantDetailHas != "" && !strings.Contains(check.Detail, tt.wantDetailHas) {
				t.Errorf("Detail = %q, want it to contain %q", check.Detail, tt.wantDetailHas)
			}
			if tt.wantDetailNotHas != "" && strings.Contains(check.Detail, tt.wantDetailNotHas) {
				t.Errorf("Detail = %q, want it to not contain %q", check.Detail, tt.wantDetailNotHas)
			}
			if check.Name != tt.cli.name {
				t.Errorf("Name = %q, want %q", check.Name, tt.cli.name)
			}
		})
	}
}

// TestCheckAgentCLI_TwoSlowCallsShareOnePerCheckBound proves a CLI
// whose version command AND whose status command each take about
// 2.5s (under cmdTimeout on their own, so neither would time out if
// given its own fresh window) are together still bounded by one
// cmdTimeout window for the whole check, not by a fresh window for
// each of its two exec calls (which would let the two 2.5s calls add
// up to about 5s without either ever registering as a timeout).
func TestCheckAgentCLI_TwoSlowCallsShareOnePerCheckBound(t *testing.T) {
	installFakeBinary(t, "claude", `if [ "$1" = "--version" ]; then
  sleep 2.5
  echo "claude version 1.2.3"
  exit 0
fi
sleep 2.5
exit 1
`)

	start := time.Now()
	check := checkAgentCLI(context.Background(), claudeCLI)
	elapsed := time.Since(start)

	if elapsed > 4*time.Second {
		t.Errorf("elapsed = %v, want within one ~3s per-check bound, not ~5s (version + status each getting their own)", elapsed)
	}
	if check.Level == OK {
		t.Errorf("Level = OK, want a timeout to produce a non-OK result")
	}
}
