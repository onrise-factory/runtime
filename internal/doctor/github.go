package doctor

import (
	"context"
	"os"
)

// checkGitHub reports whether GitHub access is available: GITHUB_TOKEN
// or GH_TOKEN set (presence only, the value is never read into a
// Check), or gh installed and logged in. It never resolves an actual
// token value and never runs `gh auth token`, the one gh subcommand
// that would print one.
func checkGitHub(ctx context.Context) Check {
	if os.Getenv("GITHUB_TOKEN") != "" {
		return Check{"github", OK, "GITHUB_TOKEN is set"}
	}
	if os.Getenv("GH_TOKEN") != "" {
		return Check{"github", OK, "GH_TOKEN is set"}
	}
	if err := runProbe(ctx, "gh", "auth", "status"); err == nil {
		return Check{"github", OK, "gh is installed and logged in"}
	}
	return Check{"github", FAIL, "no GITHUB_TOKEN/GH_TOKEN set and gh is not installed or not logged in; fix: set GITHUB_TOKEN or GH_TOKEN, or install gh and run `gh auth login`"}
}
