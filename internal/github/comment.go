package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Comment is the subset of a GitHub issue/PR conversation comment this
// client reads.
type Comment struct {
	ID          int64
	Body        string
	AuthorID    int64
	AuthorLogin string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// commentWire is the subset of GitHub's issue/PR comment JSON payload this
// package decodes.
type commentWire struct {
	ID        int64     `json:"id"`
	Body      string    `json:"body"`
	User      ghUser    `json:"user"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ErrInvalidMarkerField is wrapped into the error ValidateMarkerFields
// (and, through it, PostComment) returns when run, step or attempt
// contains a character sequence that would corrupt the marker's own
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

// ValidateMarkerFields returns an error wrapping ErrInvalidMarkerField if
// run, step or attempt contains a character sequence that would corrupt
// Marker's own syntax. Callers that build a marker from external input
// (PostComment does, for its own run/step/attempt parameters) call this
// before Marker, so a malformed field is rejected before Marker ever
// builds a broken comment string.
func ValidateMarkerFields(run, step, attempt string) error {
	if err := validateMarkerField("run", run); err != nil {
		return err
	}
	if err := validateMarkerField("step", step); err != nil {
		return err
	}
	return validateMarkerField("attempt", attempt)
}

// Marker returns the hidden marker this package's comments carry:
// "<!-- onrise:run=<run>;step=<step>;attempt=<attempt> -->". It performs
// no validation of its own — callers taking run/step/attempt from
// external input should call ValidateMarkerFields first.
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

// commentSearchTimeout bounds FindCommentByMarker's whole paginated search
// when the caller's own ctx carries no deadline of its own, so an endless
// (and never-repeating, so the cycle guard below wouldn't catch it) chain
// of next links still can't run forever. There is deliberately no
// page-count limit: AC2 requires searching every page a legitimate issue
// or PR might have, however many that is — only a repeated page (a cycle)
// or running out of time ends the search early. If ctx already carries a
// deadline, that deadline is used instead and this var has no effect. A
// test shortens this var for the duration of its run.
var commentSearchTimeout = 5 * time.Minute

// sameOriginPath reports whether next (an absolute URL, as the Link
// header's rel="next" entry must be) has the same scheme and host
// (hostname plus port) as base, and carries no userinfo component. If so,
// it returns next's path (and query, if any) — the only part safe to
// combine with the client's own baseURL for the next request. Rejecting
// any other shape guards against a malicious or buggy Link header
// redirecting a follow-up request — bearer token included — to a
// different host: naive prefix-matching (for example
// strings.TrimPrefix(next, base)) is fooled by a URL of the form
// "http://<base-host>@attacker-host/...", where everything before "@" is
// merely userinfo and attacker-host is net/url's actual parsed Host.
func sameOriginPath(base, next string) (path string, ok bool) {
	baseURL, err := url.Parse(base)
	if err != nil {
		return "", false
	}
	nextURL, err := url.Parse(next)
	if err != nil {
		return "", false
	}
	if nextURL.User != nil {
		return "", false
	}
	if nextURL.Scheme != baseURL.Scheme || nextURL.Host != baseURL.Host {
		return "", false
	}

	path = nextURL.Path
	if nextURL.RawQuery != "" {
		path += "?" + nextURL.RawQuery
	}
	return path, true
}

// FindCommentByMarker searches every page of owner/repo's issue #number
// conversation comments (paginating via the Link response header) for a
// body containing marker whose author's numeric ID matches the token's own
// authenticated user. found is false if no such comment exists — including
// when a comment with that marker text exists but was authored by someone
// else.
func (c *Client) FindCommentByMarker(ctx context.Context, owner, repo string, number int, marker string) (Comment, bool, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, commentSearchTimeout)
		defer cancel()
	}

	me, err := c.authenticatedUser(ctx)
	if err != nil {
		return Comment{}, false, err
	}

	path := fmt.Sprintf("/repos/%s/%s/issues/%d/comments?per_page=100", owner, repo, number)
	seen := make(map[string]bool)

	for {
		if err := ctx.Err(); err != nil {
			return Comment{}, false, fmt.Errorf("github: comment search timed out: %w", c.sanitizeRequestErr(err))
		}
		if seen[path] {
			return Comment{}, false, fmt.Errorf("github: comment search Link header repeated page %q", c.redact(path))
		}
		seen[path] = true

		var entries []commentWire
		headers, err := c.request(ctx, http.MethodGet, path, nil, &entries)
		if err != nil {
			return Comment{}, false, err
		}

		for _, entry := range entries {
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
		nextPath, ok := sameOriginPath(c.baseURL, next)
		if !ok {
			return Comment{}, false, fmt.Errorf("github: Link header next URL %q is not same-origin with the API host", c.redact(next))
		}
		path = nextPath
	}
}

// PostComment posts body, prefixed with Marker(run, step, attempt), to
// owner/repo's issue #number conversation — unless FindCommentByMarker
// already finds that marker authored by the token's own user, in which
// case it returns the existing comment and created=false without making a
// POST.
func (c *Client) PostComment(ctx context.Context, owner, repo string, number int, run, step, attempt, body string) (Comment, bool, error) {
	if err := ValidateMarkerFields(run, step, attempt); err != nil {
		return Comment{}, false, err
	}
	marker := Marker(run, step, attempt)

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
