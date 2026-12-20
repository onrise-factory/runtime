package github

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// PullRequest is the subset of a GitHub pull request this client reads.
type PullRequest struct {
	Number  int
	HTMLURL string
	State   string
	Head    string // head branch name, no owner prefix
	Draft   bool
}

// prWire is the subset of GitHub's pull-request JSON payload this package
// decodes.
type prWire struct {
	Number  int    `json:"number"`
	HTMLURL string `json:"html_url"`
	State   string `json:"state"`
	Draft   bool   `json:"draft"`
	Head    struct {
		Ref string `json:"ref"`
	} `json:"head"`
}

func mapPRWire(w prWire) PullRequest {
	return PullRequest{
		Number:  w.Number,
		HTMLURL: w.HTMLURL,
		State:   w.State,
		Head:    w.Head.Ref,
		Draft:   w.Draft,
	}
}

// findOpenPR returns the first open pull request for head in owner/repo,
// or nil if there is none.
func (c *Client) findOpenPR(ctx context.Context, owner, repo, head string) (*PullRequest, error) {
	path := fmt.Sprintf("/repos/%s/%s/pulls?head=%s&state=open", owner, repo, url.QueryEscape(owner+":"+head))

	var wire []prWire
	if _, err := c.request(ctx, http.MethodGet, path, nil, &wire); err != nil {
		return nil, err
	}
	if len(wire) == 0 {
		return nil, nil
	}
	pr := mapPRWire(wire[0])
	return &pr, nil
}

// OpenDraftPR opens a draft pull request from head into base (branch
// names, no owner/repo prefix) in owner/repo, titled title with body. If
// an open pull request for head already exists, it is returned unchanged
// and no POST /pulls is made — idempotent across retries.
func (c *Client) OpenDraftPR(ctx context.Context, owner, repo, head, base, title, body string) (PullRequest, error) {
	existing, err := c.findOpenPR(ctx, owner, repo, head)
	if err != nil {
		return PullRequest{}, err
	}
	if existing != nil {
		return *existing, nil
	}

	path := fmt.Sprintf("/repos/%s/%s/pulls", owner, repo)
	reqBody := struct {
		Title string `json:"title"`
		Body  string `json:"body"`
		Head  string `json:"head"`
		Base  string `json:"base"`
		Draft bool   `json:"draft"`
	}{Title: title, Body: body, Head: head, Base: base, Draft: true}

	var wire prWire
	if _, err := c.request(ctx, http.MethodPost, path, reqBody, &wire); err != nil {
		return PullRequest{}, err
	}
	return mapPRWire(wire), nil
}
