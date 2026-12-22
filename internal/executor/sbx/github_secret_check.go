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

// githubSecretCheckTimeout bounds both secret ls calls together. It is a
// package-level variable, not a constant, so a test can shorten it to
// exercise the cancellation path without a real 20s wait.
var githubSecretCheckTimeout = 20 * time.Second

// GitHubSecretError reports that sbx has a stored GitHub secret that
// applies to the sandbox the executor just created, or that the check
// could not establish whether one does. Unclear is true in the second
// case: the check itself failed to run or returned something other than
// a well-formed listing.
type GitHubSecretError struct {
	Unclear bool
}

func (e *GitHubSecretError) Error() string {
	if e.Unclear {
		return fmt.Sprintf("%s: sbx secret ls did not give a clear answer; check the sbx version", ErrGitHubSecret)
	}
	return fmt.Sprintf("%s: sbx has a stored GitHub secret that applies to this sandbox; remove it with `sbx secret rm github`, or store it only for the sandboxes that need it (remove it, then `sbx secret set github --sandbox <other-sandbox>`); for custom secrets, run `sbx secret ls` to see them", ErrGitHubSecret)
}
func (e *GitHubSecretError) Unwrap() error        { return ErrGitHubSecret }
func (e *GitHubSecretError) Is(target error) bool { return target == ErrGitHubSecret }
func (e *GitHubSecretError) ExitCode() int        { return 2 }

// secretListing mirrors the shape of `sbx secret ls --json`. Secrets and
// CustomSecrets are pointers so a missing or JSON-null field (as
// opposed to a present, empty array) can be told apart from a usable
// answer: both are treated as unclear.
type secretListing struct {
	Secrets       *[]secretEntry       `json:"secrets"`
	CustomSecrets *[]customSecretEntry `json:"custom_secrets"`
}

// secretEntry is the one shape checkGithubSecret reads from a `secrets`
// entry. Type and Name are pointers for the same reason as above: an
// entry missing either field is unclear, not silently "does not apply".
type secretEntry struct {
	Type *string `json:"type"`
	Name *string `json:"name"`
}

// customSecretEntry is the one shape checkGithubSecret reads from a
// `custom_secrets` entry.
type customSecretEntry struct {
	Targets *[]string `json:"targets"`
}

// parseListing decodes one `secret ls --json` answer. unclear is true
// for invalid JSON, a missing or null top-level array, or an entry
// missing a field the rule below reads.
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
// match github.com or a subdomain of it. It errs towards applying: an
// unparseable or unusual target applies rather than being waved through.
//
// It lower-cases the target, drops a trailing numeric port, and drops
// any leading label that is exactly "*" or "**". What remains applies
// when it is empty, still contains a character other than a letter,
// digit, "-" or ".", is exactly "github.com" or ends in ".github.com",
// or — only when a leading wildcard label was dropped — is a parent
// domain of github.com (so "*.com" applies, but "*.example.com" does
// not). Everything else does not apply.
func githubSecretApplies(target string) bool {
	t := strings.ToLower(target)

	if idx := strings.LastIndex(t, ":"); idx >= 0 {
		port := t[idx+1:]
		if port != "" {
			allDigits := true
			for _, r := range port {
				if r < '0' || r > '9' {
					allDigits = false
					break
				}
			}
			if allDigits {
				t = t[:idx]
			}
		}
	}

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
	if hadWildcard && strings.HasSuffix("github.com", "."+t) {
		return true
	}
	return false
}

// checkGithubSecret looks for a stored sbx GitHub secret that applies
// to the named sandbox, with two scoped `secret ls --json` calls (the
// sandbox's own secrets, then the global ones): two scoped queries
// avoid relying on the label sbx gives the global scope, which design.md
// records as never having been observed. Neither call uses --service,
// because that filter drops custom_secrets entirely.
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
