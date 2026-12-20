package doctor

import (
	"context"
	"strings"
)

// agentCLI describes one agent CLI's check: its binary name, the
// status/login subcommand that proves it is logged in (nil when the
// CLI has no such command), and the level a missing binary reports at.
type agentCLI struct {
	name         string
	binary       string
	statusArgs   []string
	missingLevel Level
}

var (
	claudeCLI = agentCLI{name: "claude", binary: "claude", statusArgs: []string{"auth", "status"}, missingLevel: FAIL}
	codexCLI  = agentCLI{name: "codex", binary: "codex", statusArgs: []string{"login", "status"}, missingLevel: FAIL}
	sbxCLI    = agentCLI{name: "sbx", binary: "sbx", statusArgs: nil, missingLevel: WARN}
)

// checkAgentCLI reports whether cli's binary is installed and, when it
// has a status command, logged in. A CLI with no status command
// (statusArgs == nil) always reports WARN once installed, since its
// login state cannot be verified without running it.
func checkAgentCLI(ctx context.Context, cli agentCLI) Check {
	version, err := runVersion(ctx, cli.binary, "--version")
	if err != nil {
		return Check{cli.name, cli.missingLevel, cli.binary + " not found; fix: install it and log in"}
	}
	if cli.statusArgs == nil {
		return Check{cli.name, WARN, "login cannot be verified without running the CLI; run `" + cli.name + " login` if it is not logged in"}
	}
	if err := runProbe(ctx, cli.binary, cli.statusArgs...); err != nil {
		return Check{cli.name, FAIL, cli.name + " is installed but not logged in; fix: run `" + cli.binary + " " + strings.Join(cli.statusArgs, " ") + "`"}
	}
	return Check{cli.name, OK, version}
}
