// Package static embeds the vendored and locally-authored UI assets served
// under the gallery's /static/ URL prefix.
package static

import (
	"embed"
	"net/http"
)

//go:embed vendor icons app.css app.js VENDOR.md
var Files embed.FS

// Handler serves Files over HTTP. Callers mount it under their chosen URL
// prefix, typically with http.StripPrefix.
func Handler() http.Handler {
	return http.FileServerFS(Files)
}
