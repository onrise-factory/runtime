package doctor

import (
	"context"
	"os/exec"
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
// login state cannot be verified without running it. "Installed" means
// found on PATH: a CLI whose --version happens to fail is still
// installed, not missing, so that failure is reported as its own
// condition rather than folded into the missing-binary message. Both
// exec calls this makes share one cmdTimeout deadline, so a CLI with a
// slow version command and a slow status command together cannot take
// longer than one check's own timeout window.
func checkAgentCLI(ctx context.Context, cli agentCLI) Check {
	ctx, cancel := context.WithTimeout(ctx, cmdTimeout)
	defer cancel()

	if _, err := exec.LookPath(cli.binary); err != nil {
		return Check{cli.name, cli.missingLevel, cli.binary + " not found; fix: install it and log in"}
	}

	version, err := runVersion(ctx, cli.binary, "--version")

	if cli.statusArgs == nil {
		return Check{cli.name, WARN, "login cannot be verified without running the CLI; run `" + cli.name + " login` if it is not logged in"}
	}
	if err != nil {
		return Check{cli.name, cli.missingLevel, cli.name + " is installed but its version check failed: " + err.Error() + "; fix: run `" + cli.binary + " --version` directly"}
	}
	if err := runProbe(ctx, cli.binary, cli.statusArgs...); err != nil {
		return Check{cli.name, FAIL, cli.name + " is installed but not logged in; fix: run `" + cli.binary + " " + strings.Join(cli.statusArgs, " ") + "`"}
	}
	return Check{cli.name, OK, sanitizeVersionOutput(version)}
}
