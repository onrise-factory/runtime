package github

import (
	"context"
	"net/http"
)

// ghUser is the subset of GitHub's authenticated-user JSON payload this
// package reads.
type ghUser struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
}

// authenticatedUser returns the GitHub user the client's token belongs to.
// It calls GET /user at most once per *Client, regardless of how many
// times or how concurrently it is called; every call returns the same
// memoized result once the first completes.
func (c *Client) authenticatedUser(ctx context.Context) (ghUser, error) {
	c.userOnce.Do(func() {
		_, c.userErr = c.request(ctx, http.MethodGet, "/user", nil, &c.userVal)
	})
	return c.userVal, c.userErr
}
