package github

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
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
	// "-c credential.helper=" resets git's credential-helper list to empty
	// for this invocation only — never written to .git/config — so a
	// helper configured in the repository's, the user's or the system's
	// own config (e.g. "store", which would persist the token to disk) is
	// never consulted or invoked. GIT_ASKPASS alone supplies the token.
	args := append([]string{"-C", worktreeDir, "-c", "credential.helper="}, buildPushArgs(branch, expectedCommit)...)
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

// ErrPushRejected is wrapped into the error Push returns when git push
// rejects the push (non-fast-forward outside onrise/*, or a stale
// --force-with-lease on an onrise/* branch).
var ErrPushRejected = errors.New("github: push rejected")

// pushTimeout bounds the git push subprocess, so it can never hang
// forever even when the caller's own ctx carries no deadline. A test
// shortens this var for the duration of its run.
var pushTimeout = 60 * time.Second

// pushRejectionMarkers are substrings of git's own English push-rejection
// messages that identify a divergence rejection, as opposed to any other
// push failure (bad credentials, unreachable remote, a worktree path that
// isn't a git repository).
var pushRejectionMarkers = []string{"rejected", "non-fast-forward", "fetch first", "stale info"}

// Push pushes branch from the repository at worktreeDir to the "origin"
// remote using the git CLI, authenticating via GIT_ASKPASS so the token
// never appears in argv or in the remote URL. For a branch with the
// "onrise/" prefix, expectedCommit is required and the push uses
// --force-with-lease=refs/heads/<branch>:<expectedCommit>; expectedCommit
// is ignored for any other branch, which is pushed without forcing and
// fails (wrapping ErrPushRejected) if the remote has diverged.
func (c *Client) Push(ctx context.Context, worktreeDir, branch, expectedCommit string) error {
	ctx, cancel := context.WithTimeout(ctx, pushTimeout)
	defer cancel()

	if strings.HasPrefix(branch, "onrise/") && expectedCommit == "" {
		return fmt.Errorf("github: push to %s: an onrise/ branch requires an expected commit", branch)
	}

	askpassPath, cleanup, err := writeAskpassHelper()
	if err != nil {
		return err
	}
	defer cleanup()

	cmd := buildPushCmd(ctx, worktreeDir, branch, expectedCommit, c.token, askpassPath)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}

	// exec.CommandContext kills the process on ctx expiry but (with
	// WaitDelay left unset) does not itself wrap ctx.Err() into the
	// returned error, so check it directly: a push killed by its own
	// deadline is "github: git push failed: signal: killed" otherwise,
	// not identifiable via errors.Is(err, context.DeadlineExceeded).
	if ctxErr := ctx.Err(); ctxErr != nil {
		return fmt.Errorf("github: git push timed out: %w", ctxErr)
	}

	msg := c.redact(string(out))
	for _, marker := range pushRejectionMarkers {
		if strings.Contains(msg, marker) {
			return fmt.Errorf("%w: %s", ErrPushRejected, msg)
		}
	}
	return fmt.Errorf("github: git push failed: %w: %s", err, msg)
}
