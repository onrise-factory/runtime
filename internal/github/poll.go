package github

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// PollPage is one conditional listing response.
type PollPage[T any] struct {
	Items            []T
	ETag             string
	NotModified      bool
	Remaining, Limit int
	Reset            time.Time
}

func page[T any](items []T, headers http.Header) PollPage[T] {
	remaining, _ := strconv.Atoi(headers.Get("X-RateLimit-Remaining"))
	limit, _ := strconv.Atoi(headers.Get("X-RateLimit-Limit"))
	reset, _ := strconv.ParseInt(headers.Get("X-RateLimit-Reset"), 10, 64)
	p := PollPage[T]{Items: items, ETag: headers.Get("ETag"), Remaining: remaining, Limit: limit}
	if reset > 0 {
		p.Reset = time.Unix(reset, 0)
	}
	return p
}

func pollPath(base string, since time.Time) string {
	if since.IsZero() {
		return base
	}
	return base + "?since=" + url.QueryEscape(since.UTC().Format(time.RFC3339))
}

// ListIssues lists issues updated since since, conditionally using etag.
func (c *Client) ListIssues(ctx context.Context, owner, repo string, since time.Time, etag string) (PollPage[Issue], error) {
	path := pollPath(fmt.Sprintf("/repos/%s/%s/issues", owner, repo), since)
	var entries []issueWire
	h, err := c.requestWithETag(ctx, http.MethodGet, path, nil, &entries, etag)
	if err != nil {
		return PollPage[Issue]{}, err
	}
	p := page(make([]Issue, 0, len(entries)), h)
	p.NotModified = h.Get("X-Onrise-Not-Modified") == "true"
	for _, v := range entries {
		labels := make([]string, 0, len(v.Labels))
		for _, l := range v.Labels {
			labels = append(labels, l.Name)
		}
		p.Items = append(p.Items, Issue{Owner: owner, Repo: repo, Number: v.Number, Title: v.Title, Body: v.Body, State: v.State, HTMLURL: v.HTMLURL, Author: v.User.Login, UpdatedAt: v.UpdatedAt, Labels: labels, IsPullRequest: v.PullRequest != nil})
	}
	return p, nil
}

// ListComments lists conversation comments on an issue or PR.
func (c *Client) ListComments(ctx context.Context, owner, repo string, number int, since time.Time, etag string) (PollPage[Comment], error) {
	path := pollPath(fmt.Sprintf("/repos/%s/%s/issues/%d/comments", owner, repo, number), since)
	var entries []commentWire
	h, err := c.requestWithETag(ctx, http.MethodGet, path, nil, &entries, etag)
	if err != nil {
		return PollPage[Comment]{}, err
	}
	p := page(make([]Comment, 0, len(entries)), h)
	p.NotModified = h.Get("X-Onrise-Not-Modified") == "true"
	for _, v := range entries {
		p.Items = append(p.Items, Comment{ID: v.ID, Body: v.Body, AuthorID: v.User.ID, AuthorLogin: v.User.Login, UpdatedAt: v.UpdatedAt, CreatedAt: v.CreatedAt})
	}
	return p, nil
}
