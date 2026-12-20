package github

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

// Comment is the subset of a GitHub issue/PR conversation comment this
// client reads.
type Comment struct {
	ID          int64
	Body        string
	AuthorID    int64
	AuthorLogin string
}

// commentWire is the subset of GitHub's issue/PR comment JSON payload this
// package decodes.
type commentWire struct {
	ID   int64  `json:"id"`
	Body string `json:"body"`
	User ghUser `json:"user"`
}

// Marker returns the hidden marker this package's comments carry.
func Marker(run, step, attempt string) string {
	return fmt.Sprintf("<!-- onrise:run=%s;step=%s;attempt=%s -->", run, step, attempt)
}

// linkNextRe extracts the URL of a "rel=\"next\"" entry from an HTTP Link
// header's comma-separated value.
var linkNextRe = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

// parseLinkHeader reports whether h (an HTTP Link header value) carries a
// "rel=\"next\"" entry, and if so, its URL.
func parseLinkHeader(h string) (next string, ok bool) {
	if h == "" {
		return "", false
	}
	for _, part := range strings.Split(h, ",") {
		if m := linkNextRe.FindStringSubmatch(strings.TrimSpace(part)); m != nil {
			return m[1], true
		}
	}
	return "", false
}

// FindCommentByMarker searches every page of owner/repo's issue #number
// conversation comments (paginating via the Link response header) for a
// body containing marker whose author's numeric ID matches the token's own
// authenticated user. found is false if no such comment exists — including
// when a comment with that marker text exists but was authored by someone
// else.
func (c *Client) FindCommentByMarker(ctx context.Context, owner, repo string, number int, marker string) (Comment, bool, error) {
	me, err := c.authenticatedUser(ctx)
	if err != nil {
		return Comment{}, false, err
	}

	path := fmt.Sprintf("/repos/%s/%s/issues/%d/comments?per_page=100", owner, repo, number)
	for {
		var page []commentWire
		headers, err := c.request(ctx, http.MethodGet, path, nil, &page)
		if err != nil {
			return Comment{}, false, err
		}

		for _, entry := range page {
			if strings.Contains(entry.Body, marker) && entry.User.ID == me.ID {
				return Comment{
					ID:          entry.ID,
					Body:        entry.Body,
					AuthorID:    entry.User.ID,
					AuthorLogin: entry.User.Login,
				}, true, nil
			}
		}

		next, ok := parseLinkHeader(headers.Get("Link"))
		if !ok {
			return Comment{}, false, nil
		}
		path = strings.TrimPrefix(next, c.baseURL)
	}
}
