package github

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// askpassTokenEnv is the environment variable the askpass helper reads the
// token back from. The token itself is placed only here, in a subprocess's
// env — never in argv, never on disk.
const askpassTokenEnv = "ONRISE_GITHUB_ASKPASS_TOKEN" //nolint:gosec // this is an env var name, not a credential value

// buildPushArgs returns git push's own arguments (everything after
// "-C <dir>"), given branch and expectedCommit (used only when branch has
// the "onrise/" prefix, where it is required and non-empty).
func buildPushArgs(branch, expectedCommit string) []string {
	args := []string{"push"}
	if strings.HasPrefix(branch, "onrise/") {
		args = append(args, fmt.Sprintf("--force-with-lease=refs/heads/%s:%s", branch, expectedCommit))
	}
	args = append(args, "origin", branch+":"+branch)
	return args
}

// buildPushCmd constructs, but does not run, the *exec.Cmd for pushing
// branch from worktreeDir to "origin", wiring GIT_ASKPASS,
// GIT_TERMINAL_PROMPT=0 and askpassTokenEnv onto cmd.Env (appended to
// os.Environ()) — the token is never placed in cmd.Args.
func buildPushCmd(ctx context.Context, worktreeDir, branch, expectedCommit, token, askpassPath string) *exec.Cmd {
	args := append([]string{"-C", worktreeDir}, buildPushArgs(branch, expectedCommit)...)
	cmd := exec.CommandContext(ctx, "git", args...) //nolint:gosec // args are built from caller-controlled branch/commit values, never shell-interpreted
	cmd.Env = append(os.Environ(),
		"GIT_ASKPASS="+askpassPath,
		"GIT_TERMINAL_PROMPT=0",
		askpassTokenEnv+"="+token,
	)
	return cmd
}

// askpassScript is a fixed, literal shell script with no token or caller
// input interpolated into it: when git invokes it as GIT_ASKPASS, it
// prints the token back from its own process's environment.
const askpassScript = "#!/bin/sh\nexec printf '%s' \"$" + askpassTokenEnv + "\"\n"

// writeAskpassHelper writes askpassScript to a fresh, private temp file
// and returns its path and a cleanup func that removes it. The token
// itself is never written to disk — only this fixed, token-free script.
func writeAskpassHelper() (path string, cleanup func(), err error) {
	dir, err := os.MkdirTemp("", "onrise-askpass-")
	if err != nil {
		return "", nil, fmt.Errorf("github: create askpass temp dir: %w", err)
	}
	cleanup = func() { _ = os.RemoveAll(dir) }

	path = filepath.Join(dir, "askpass.sh")
	if err := os.WriteFile(path, []byte(askpassScript), 0o700); err != nil { //nolint:gosec // must be executable (0700) to run as GIT_ASKPASS; it holds no token or secret, only a fixed literal script
		cleanup()
		return "", nil, fmt.Errorf("github: write askpass helper: %w", err)
	}
	if err := os.Chmod(path, 0o700); err != nil { //nolint:gosec // see above: executable bit is required, the file itself carries no secret
		cleanup()
		return "", nil, fmt.Errorf("github: chmod askpass helper: %w", err)
	}
	return path, cleanup, nil
}
