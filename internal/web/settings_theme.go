package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/onrise-factory/runtime/internal/config"
)

// maxPutThemeBodyBytes bounds a PUT /api/v1/settings/theme request
// body. A request over this limit is rejected with 400 before any JSON
// decoding is attempted, and any error message built from the body
// (such as an unknown theme id echoed back) is bounded by this same
// limit.
const maxPutThemeBodyBytes = 4096

// themeResponse is the JSON shape of every success response from
// either handler, and of a PUT request body.
type themeResponse struct {
	Theme string `json:"theme"`
	Mode  string `json:"mode"`
}

// errorResponse is the JSON shape of every error response, from
// either handler, at any status code.
type errorResponse struct {
	Error string `json:"error"`
}

// NewGetThemeHandler returns an http.HandlerFunc that responds to a GET
// request with the theme currently stored in store, as JSON
// {"theme":"<id>","mode":"<mode>"}. It is not registered on any mux or
// server by this package; mounting it behind auth is P2-13's job.
func NewGetThemeHandler(store *config.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			writeMethodNotAllowed(w, http.MethodGet)
			return
		}

		theme, err := store.Theme()
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeThemeJSON(w, http.StatusOK, theme)
	}
}

// NewPutThemeHandler returns an http.HandlerFunc that validates a PUT
// request body {"theme":"<id>","mode":"<mode>"} against the one
// built-in theme and the three known modes, persists it atomically on
// success, and echoes the new value. An unknown theme or mode, or a
// malformed body, is rejected with 400 and store is left untouched. It
// is not registered on any mux or server by this package; mounting it
// behind auth is P2-13's job.
func NewPutThemeHandler(store *config.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			writeMethodNotAllowed(w, http.MethodPut)
			return
		}

		var body themeResponse
		if err := decodeThemeBody(w, r.Body, &body); err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid JSON body: "+err.Error())
			return
		}

		theme := config.Theme{ID: body.Theme, Mode: body.Mode}
		if err := store.SetTheme(theme); err != nil {
			switch {
			case errors.Is(err, config.ErrUnknownTheme):
				writeJSONError(w, http.StatusBadRequest, "unknown theme id "+quote(body.Theme))
			case errors.Is(err, config.ErrUnknownMode):
				writeJSONError(w, http.StatusBadRequest, "unknown theme mode "+quote(body.Mode))
			default:
				writeJSONError(w, http.StatusInternalServerError, err.Error())
			}
			return
		}

		writeThemeJSON(w, http.StatusOK, theme)
	}
}

// decodeThemeBody reads a PUT request body bounded to
// maxPutThemeBodyBytes, decodes it as JSON into dst, and rejects
// unknown fields and any trailing data after the single JSON value
// (both of which are quietly accepted by a bare json.Unmarshal).
func decodeThemeBody(w http.ResponseWriter, body io.ReadCloser, dst *themeResponse) error {
	bounded := http.MaxBytesReader(w, body, maxPutThemeBodyBytes)
	dec := json.NewDecoder(bounded)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data after JSON value")
	}
	return nil
}

// quote wraps s in double quotes the same way fmt's %q verb would for
// a plain string, without pulling in fmt just for this.
func quote(s string) string {
	b, err := json.Marshal(s)
	if err != nil {
		return `""`
	}
	return string(b)
}

// writeThemeJSON writes status and theme's JSON encoding as the
// response body.
func writeThemeJSON(w http.ResponseWriter, status int, theme config.Theme) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(themeResponse{Theme: theme.ID, Mode: theme.Mode})
}

// writeJSONError writes status and {"error": message} as the response
// body.
func writeJSONError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(errorResponse{Error: message})
}

// writeMethodNotAllowed writes a 405 response naming the one method
// this handler accepts, in both the Allow header and the JSON error
// body.
func writeMethodNotAllowed(w http.ResponseWriter, allowed string) {
	w.Header().Set("Allow", allowed)
	writeJSONError(w, http.StatusMethodNotAllowed, "method not allowed")
}
