package github

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// ErrInvalidIssueURL is wrapped into ParseIssueURL's error for any input
// that is not an issue URL.
var ErrInvalidIssueURL = errors.New("github: invalid issue URL")

// ParseIssueURL accepts only https://github.com/<owner>/<repo>/issues/<n>.
// A pull-request URL (.../pull/<n>), a non-github.com host, or a malformed
// URL returns an error satisfying errors.Is(err, ErrInvalidIssueURL).
func ParseIssueURL(raw string) (owner, repo string, number int, err error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", 0, fmt.Errorf("%w: %q: %v", ErrInvalidIssueURL, raw, err)
	}
	if u.Scheme != "https" || u.Host != "github.com" {
		return "", "", 0, fmt.Errorf("%w: %q: not a github.com URL", ErrInvalidIssueURL, raw)
	}

	segments := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(segments) != 4 || segments[2] != "issues" {
		return "", "", 0, fmt.Errorf("%w: %q: not an issue URL", ErrInvalidIssueURL, raw)
	}

	owner, repo = segments[0], segments[1]
	if owner == "" || repo == "" {
		return "", "", 0, fmt.Errorf("%w: %q: missing owner or repo", ErrInvalidIssueURL, raw)
	}

	number, err = strconv.Atoi(segments[3])
	if err != nil || number <= 0 {
		return "", "", 0, fmt.Errorf("%w: %q: invalid issue number", ErrInvalidIssueURL, raw)
	}

	return owner, repo, number, nil
}
