package web

import (
	"fmt"
	"net/url"
)

// TokenQueryParam is the query-parameter name BuildUIURL attaches the
// token under, and the name AuthMiddleware checks when a credential
// arrives as a query parameter rather than an Authorization header.
// Named by this task; documented here and in the pull request, since
// nothing in the existing codebase names a convention to anchor on.
const TokenQueryParam = "token"

// BuildUIURL returns "http://127.0.0.1:<port>/" with token attached
// as the TokenQueryParam query-parameter value, percent-escaped by
// net/url the same way any other query value would be. BuildUIURL
// does not call TokenStore itself and does not validate token's
// shape — it is agnostic to the credential's form, so a caller is
// free to pass it any string.
func BuildUIURL(port int, token string) string {
	u := url.URL{
		Scheme:   "http",
		Host:     fmt.Sprintf("127.0.0.1:%d", port),
		Path:     "/",
		RawQuery: url.Values{TokenQueryParam: {token}}.Encode(),
	}
	return u.String()
}
