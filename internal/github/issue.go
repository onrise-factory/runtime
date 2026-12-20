package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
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
	if u.RawQuery != "" || u.Fragment != "" {
		return "", "", 0, fmt.Errorf("%w: %q: must not carry a query string or fragment", ErrInvalidIssueURL, raw)
	}

	path := strings.TrimPrefix(u.Path, "/")
	if path == "" || strings.HasSuffix(path, "/") {
		return "", "", 0, fmt.Errorf("%w: %q: not an issue URL", ErrInvalidIssueURL, raw)
	}

	segments := strings.Split(path, "/")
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

// Issue is the subset of a GitHub issue's fields this client reads.
type Issue struct {
	Owner         string
	Repo          string
	Number        int
	Title         string
	Body          string
	State         string
	HTMLURL       string
	Author        string
	UpdatedAt     time.Time
	Labels        []string
	IsPullRequest bool
}

// issueWire is the subset of GitHub's issue JSON payload GetIssue decodes.
type issueWire struct {
	Number    int       `json:"number"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	State     string    `json:"state"`
	HTMLURL   string    `json:"html_url"`
	User      ghUser    `json:"user"`
	UpdatedAt time.Time `json:"updated_at"`
	Labels    []struct {
		Name string `json:"name"`
	} `json:"labels"`
	PullRequest *struct{} `json:"pull_request"`
}

// GetIssue fetches one issue. Every call goes through the same request
// helper as every other Client method, so it always carries ctx wrapped
// with the client's timeout and the resolved token, and a rate-limit
// response always becomes *RateLimitError.
func (c *Client) GetIssue(ctx context.Context, owner, repo string, number int) (Issue, error) {
	path := fmt.Sprintf("/repos/%s/%s/issues/%d", owner, repo, number)

	var wire issueWire
	if err := c.do(ctx, http.MethodGet, path, &wire); err != nil {
		return Issue{}, err
	}

	return Issue{
		Owner:   owner,
		Repo:    repo,
		Number:  wire.Number,
		Title:   wire.Title,
		Body:    wire.Body,
		State:   wire.State,
		HTMLURL: wire.HTMLURL,
	}, nil
}
