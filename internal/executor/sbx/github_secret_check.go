package sbx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

var ErrGitHubSecret = errors.New("sbx github secret")

// githubSecretCheckTimeout bounds both secret ls calls; a variable, not
// a constant, so a test can shorten it to exercise cancellation.
var githubSecretCheckTimeout = 20 * time.Second

// GitHubSecretError reports an applying stored GitHub secret, or that
// the check could not tell; Unclear is true in the second case.
type GitHubSecretError struct {
	Unclear bool
}

func (e *GitHubSecretError) Error() string {
	if e.Unclear {
		return fmt.Sprintf("%s: sbx secret ls did not give a clear answer; check the sbx version", ErrGitHubSecret)
	}
	return fmt.Sprintf("%s: sbx has a stored GitHub secret that applies to this sandbox; remove it with `sbx secret rm github` for a GitHub service secret, or `sbx secret rm --placeholder <placeholder>` for a custom secret (see `sbx secret ls` for its scope and placeholder), adding `--sandbox <sandbox>` to either if it is sandbox-scoped; to keep a GitHub service secret for other sandboxes, remove it this way and then run `sbx secret set github --sandbox <other-sandbox>`", ErrGitHubSecret)
}
func (e *GitHubSecretError) Unwrap() error        { return ErrGitHubSecret }
func (e *GitHubSecretError) Is(target error) bool { return target == ErrGitHubSecret }
func (e *GitHubSecretError) ExitCode() int        { return 2 }

// secretListing mirrors `sbx secret ls --json`. Both fields are
// pointers so a missing or null array reads as unclear, not empty.
type secretListing struct {
	Secrets       *[]secretEntry       `json:"secrets"`
	CustomSecrets *[]customSecretEntry `json:"custom_secrets"`
}

// secretEntry is one `secrets` entry; Type and Name are pointers so a
// missing field reads as unclear, not "does not apply".
type secretEntry struct {
	Type *string `json:"type"`
	Name *string `json:"name"`
}

// customSecretEntry is one `custom_secrets` entry.
type customSecretEntry struct {
	Targets *[]string `json:"targets"`
}

// parseListing decodes one `secret ls --json` answer; unclear covers
// invalid JSON, a missing/null array, or an entry missing a field used
// above.
func parseListing(data []byte) (secrets []secretEntry, customTargets [][]string, unclear bool) {
	var listing secretListing
	if err := json.Unmarshal(data, &listing); err != nil {
		return nil, nil, true
	}
	if listing.Secrets == nil || listing.CustomSecrets == nil {
		return nil, nil, true
	}
	for _, s := range *listing.Secrets {
		if s.Type == nil || s.Name == nil {
			return nil, nil, true
		}
		secrets = append(secrets, s)
	}
	for _, c := range *listing.CustomSecrets {
		if c.Targets == nil {
			return nil, nil, true
		}
		customTargets = append(customTargets, *c.Targets)
	}
	return secrets, customTargets, false
}

// githubSecretApplies reports whether a custom secret's target may
// match github.com or a subdomain of it. It errs towards applying.
//
// It lower-cases the target, drops a trailing numeric port and one
// trailing dot, then drops any leading "*"/"**" label. What remains
// applies when empty, when it has a character other than a letter,
// digit, "-" or ".", when it is "github.com" or ends in ".github.com",
// or — only after a dropped wildcard — when it is a parent domain of
// github.com (so "*.com" applies, but "*.example.com" does not).
func githubSecretApplies(target string) bool {
	t := strings.ToLower(target)
	if idx := strings.LastIndex(t, ":"); idx >= 0 {
		if port := t[idx+1:]; port != "" && strings.IndexFunc(port, func(r rune) bool { return r < '0' || r > '9' }) == -1 {
			t = t[:idx]
		}
	}
	t = strings.TrimSuffix(t, ".")

	hadWildcard := false
	for {
		label := t
		idx := strings.IndexByte(t, '.')
		if idx >= 0 {
			label = t[:idx]
		}
		if label != "*" && label != "**" {
			break
		}
		hadWildcard = true
		if idx < 0 {
			t = ""
			break
		}
		t = t[idx+1:]
	}

	if t == "" {
		return true
	}
	for _, r := range t {
		isLower := r >= 'a' && r <= 'z'
		isDigit := r >= '0' && r <= '9'
		if !isLower && !isDigit && r != '-' && r != '.' {
			return true
		}
	}
	if t == "github.com" || strings.HasSuffix(t, ".github.com") {
		return true
	}
	return hadWildcard && strings.HasSuffix("github.com", "."+t)
}

// checkGithubSecret looks for a stored sbx GitHub secret that applies to
// the named sandbox, via two scoped `secret ls --json` calls (the
// sandbox's own secrets, then the global ones) instead of one unscoped
// call, since sbx has no fixed label for the global scope. Neither call
// uses --service, since that filter drops custom_secrets.
func (e *Executor) checkGithubSecret(ctx context.Context, name string) error {
	checkCtx, cancel := context.WithTimeout(ctx, githubSecretCheckTimeout)
	defer cancel()

	sandboxOut, err := e.commandOutput(checkCtx, "secret", "ls", "--sandbox", name, "--json")
	if err != nil {
		return &GitHubSecretError{Unclear: true}
	}
	globalOut, err := e.commandOutput(checkCtx, "secret", "ls", "--global", "--json")
	if err != nil {
		return &GitHubSecretError{Unclear: true}
	}

	sandboxSecrets, sandboxCustom, unclear := parseListing([]byte(sandboxOut))
	if unclear {
		return &GitHubSecretError{Unclear: true}
	}
	globalSecrets, globalCustom, unclear := parseListing([]byte(globalOut))
	if unclear {
		return &GitHubSecretError{Unclear: true}
	}

	for _, s := range append(sandboxSecrets, globalSecrets...) {
		if *s.Type == "service" && *s.Name == "github" {
			return &GitHubSecretError{Unclear: false}
		}
	}
	for _, targets := range append(sandboxCustom, globalCustom...) {
		for _, target := range targets {
			if githubSecretApplies(target) {
				return &GitHubSecretError{Unclear: false}
			}
		}
	}
	return nil
}
