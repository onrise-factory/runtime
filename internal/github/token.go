package github

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
)

// ErrNoToken is wrapped (fmt.Errorf's %w) into the error New returns when
// GITHUB_TOKEN, GH_TOKEN and `gh auth token` all yield nothing. Its string
// names the three sources checked, satisfying AC1's "with a hint".
var ErrNoToken = errors.New("github: no token found; set GITHUB_TOKEN or GH_TOKEN, or run `gh auth login`")

// resolveToken checks os.Getenv("GITHUB_TOKEN"), then os.Getenv("GH_TOKEN"),
// then ghAuthToken(ctx), returning the first non-empty value. If none of the
// three yields a token, it returns an error wrapping ErrNoToken.
func resolveToken(ctx context.Context, ghAuthToken func(context.Context) (string, error)) (string, error) {
	if token := os.Getenv("GITHUB_TOKEN"); token != "" {
		return token, nil
	}
	if token := os.Getenv("GH_TOKEN"); token != "" {
		return token, nil
	}

	token, err := ghAuthToken(ctx)
	token = strings.TrimSpace(token)
	if err != nil || token == "" {
		return "", fmt.Errorf("%w (checked GITHUB_TOKEN, GH_TOKEN, gh auth token)", ErrNoToken)
	}
	return token, nil
}
