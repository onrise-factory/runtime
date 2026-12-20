package github

import (
	"context"
	"errors"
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

// ErrInvalidMarkerField is wrapped into the error Marker (and, through it,
// PostComment) returns when run, step or attempt contains a character
// sequence that would corrupt the marker's own
// "<!-- onrise:run=...;step=...;attempt=... -->" syntax: "--" or ">" would
// close the HTML comment early (exposing whatever follows as rendered
// Markdown instead of a hidden marker), and ";"/"="/a newline would be
// mistaken for one of the marker's own field separators.
var ErrInvalidMarkerField = errors.New("github: invalid marker field")

// markerFieldDisallowed lists substrings that would corrupt the marker
// comment's own syntax if present in run, step or attempt.
var markerFieldDisallowed = []string{"--", ">", ";", "=", "\n", "\r"}

// validateMarkerField returns an error wrapping ErrInvalidMarkerField if
// value contains any of markerFieldDisallowed.
func validateMarkerField(name, value string) error {
	for _, bad := range markerFieldDisallowed {
		if strings.Contains(value, bad) {
			return fmt.Errorf("%w: %s %q contains %q", ErrInvalidMarkerField, name, value, bad)
		}
	}
	return nil
}

// Marker returns the hidden marker this package's comments carry, or an
// error wrapping ErrInvalidMarkerField if run, step or attempt would
// corrupt the marker's own syntax.
func Marker(run, step, attempt string) (string, error) {
	if err := validateMarkerField("run", run); err != nil {
		return "", err
	}
	if err := validateMarkerField("step", step); err != nil {
		return "", err
	}
	if err := validateMarkerField("attempt", attempt); err != nil {
		return "", err
	}
	return fmt.Sprintf("<!-- onrise:run=%s;step=%s;attempt=%s -->", run, step, attempt), nil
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

// PostComment posts body, prefixed with Marker(run, step, attempt), to
// owner/repo's issue #number conversation — unless FindCommentByMarker
// already finds that marker authored by the token's own user, in which
// case it returns the existing comment and created=false without making a
// POST.
func (c *Client) PostComment(ctx context.Context, owner, repo string, number int, run, step, attempt, body string) (Comment, bool, error) {
	marker, err := Marker(run, step, attempt)
	if err != nil {
		return Comment{}, false, err
	}

	existing, found, err := c.FindCommentByMarker(ctx, owner, repo, number, marker)
	if err != nil {
		return Comment{}, false, err
	}
	if found {
		return existing, false, nil
	}

	path := fmt.Sprintf("/repos/%s/%s/issues/%d/comments", owner, repo, number)
	reqBody := struct {
		Body string `json:"body"`
	}{Body: marker + "\n" + body}

	var wire commentWire
	if _, err := c.request(ctx, http.MethodPost, path, reqBody, &wire); err != nil {
		return Comment{}, false, err
	}

	return Comment{
		ID:          wire.ID,
		Body:        wire.Body,
		AuthorID:    wire.User.ID,
		AuthorLogin: wire.User.Login,
	}, true, nil
}
