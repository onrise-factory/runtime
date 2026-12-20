package web

import (
	"fmt"
	"net/http"
)

// HostCheck returns net/http middleware that rejects, with 403, any
// request whose Host header is not exactly "127.0.0.1:<port>" or
// "localhost:<port>", before next (or anything wrapped inside it,
// including AuthMiddleware if composed inside) runs. port is the TCP
// port the caller's own server is listening on, so the check is
// exact-string, not a bare-host-ignoring-port compare.
//
// Status 403, not 401, matches the credential-check/Host-check split
// used throughout the rest of this project's sibling tasks: 401 is
// reserved for the credential check (AuthMiddleware).
func HostCheck(port int) func(http.Handler) http.Handler {
	loopback := fmt.Sprintf("127.0.0.1:%d", port)
	localhost := fmt.Sprintf("localhost:%d", port)

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Host != loopback && r.Host != localhost {
				writeJSONError(w, http.StatusForbidden, "forbidden host")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
