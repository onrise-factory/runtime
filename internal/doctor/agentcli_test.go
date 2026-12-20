package doctor

import (
	"context"
	"strconv"
	"strings"
	"testing"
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
		name      string
		cli       agentCLI
		setup     func(t *testing.T)
		wantLevel Level
		wantHint  bool
	}{
		{
			name: "installed and logged in",
			cli:  claudeCLI,
			setup: func(t *testing.T) {
				fakeStatusBinary(t, "claude", 0)
			},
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
			name: "installed, status subcommand fails",
			cli:  codexCLI,
			setup: func(t *testing.T) {
				fakeStatusBinary(t, "codex", 1)
			},
			wantLevel: FAIL,
			wantHint:  true,
		},
		{
			name: "installed, no status command",
			cli:  sbxCLI,
			setup: func(t *testing.T) {
				installFakeBinary(t, "sbx", "echo 'sbx version 1.0.0'\nexit 0\n")
			},
			wantLevel: WARN,
			wantHint:  true,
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
			if check.Name != tt.cli.name {
				t.Errorf("Name = %q, want %q", check.Name, tt.cli.name)
			}
		})
	}
}

func TestCheckAgentCLI_NoStatusCommandDetail(t *testing.T) {
	installFakeBinary(t, "sbx", "echo 'sbx version 1.0.0'\nexit 0\n")

	check := checkAgentCLI(context.Background(), sbxCLI)

	if !strings.Contains(check.Detail, "login cannot be verified without running the CLI") {
		t.Errorf("Detail = %q, want it to contain the no-status-command message", check.Detail)
	}
}
