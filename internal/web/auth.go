package web

import (
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/onrise-factory/runtime/internal/config"
)

// bearerPrefix is the required prefix of a well-formed Authorization
// header credential.
const bearerPrefix = "Bearer "

// AuthMiddleware returns net/http middleware that rejects, with 401,
// any request that does not present the value store.Token() returns
// right now, before next runs.
//
// The credential may arrive in either of two forms, checked in this
// order:
//
//  1. Authorization: Bearer <token> header, if the header is present
//     at all. If present but not exactly "Bearer <token>" matching
//     the current store.Token() value, the request is rejected with
//     401 — it does not fall through to check the query parameter.
//  2. The TokenQueryParam query parameter, checked only when no
//     Authorization header is present at all.
//
// store.Token() is called fresh on every single request — never once
// at AuthMiddleware construction time, never cached — so a credential
// is always checked against whatever is on disk right now: if the
// token file is replaced, the very next request is checked against
// the new value, and the old one stops working immediately.
func AuthMiddleware(store *config.TokenStore) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			current, err := store.Token()
			if err != nil {
				writeJSONError(w, http.StatusInternalServerError, err.Error())
				return
			}

			if !credentialValid(r, current) {
				writeJSONError(w, http.StatusUnauthorized, "unauthorized")
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

// credentialValid reports whether r presents current as either an
// Authorization: Bearer header or the TokenQueryParam query parameter,
// per AuthMiddleware's documented no-fallback rule: a present
// Authorization header is the only form considered when present at
// all, whether or not it is valid.
//
// Presence is checked via the canonicalized header map directly
// (len(r.Header["Authorization"]) > 0), not r.Header.Get(...) != "":
// Get returns "" both when the header is absent and when it is
// present with an empty value, which would otherwise let a
// present-but-empty Authorization header silently fall through to the
// query parameter — exactly the no-fallback rule this function exists
// to enforce.
func credentialValid(r *http.Request, current string) bool {
	if values := r.Header[http.CanonicalHeaderKey("Authorization")]; len(values) > 0 {
		presented, ok := strings.CutPrefix(values[0], bearerPrefix)
		if !ok {
			return false
		}
		return constantTimeEqual(presented, current)
	}
	return constantTimeEqual(r.URL.Query().Get(TokenQueryParam), current)
}

// constantTimeEqual compares a and b in constant time once their
// lengths are confirmed equal. The length check itself is on public
// information (token length is fixed, not secret), so it is not a
// timing side channel; feeding mismatched lengths to
// subtle.ConstantTimeCompare would just report unequal without
// comparing bytes, so this is table-stakes ConstantTimeCompare usage,
// not a shortcut around it.
func constantTimeEqual(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
