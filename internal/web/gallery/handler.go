package gallery

import (
	"net/http"
	"sort"
	"strings"

	"github.com/onrise-factory/runtime/internal/web/static"
)

// componentName returns the text before the first "/" in a registry entry
// name, e.g. "StatusBadge/queued" -> "StatusBadge".
func componentName(name string) string {
	prefix, _, _ := strings.Cut(name, "/")
	return prefix
}

func groups() []string {
	seen := map[string]bool{}
	var names []string
	for _, e := range Entries {
		if !seen[e.Group] {
			seen[e.Group] = true
			names = append(names, e.Group)
		}
	}
	sort.Strings(names)
	return names
}

func entriesInGroup(group string) []Entry {
	var matched []Entry
	for _, e := range Entries {
		if e.Group == group {
			matched = append(matched, e)
		}
	}
	return matched
}

func indexHandler(w http.ResponseWriter, r *http.Request) {
	if err := Page("ONRISE UI Gallery", IndexBody(groups())).Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func groupHandler(w http.ResponseWriter, r *http.Request) {
	group := r.PathValue("group")
	entries := entriesInGroup(group)
	if len(entries) == 0 {
		http.NotFound(w, r)
		return
	}
	if err := Page(group, GroupBody(entries)).Render(r.Context(), w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// cspMiddleware sets the gallery's one security header on every response.
func cspMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'")
		next.ServeHTTP(w, r)
	})
}

// Handler serves the whole gallery: the index page, one page per group,
// and the static assets they reference, all carrying the CSP header.
func Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", indexHandler)
	mux.HandleFunc("GET /g/{group}", groupHandler)
	mux.Handle("GET /static/", http.StripPrefix("/static/", static.Handler()))
	return cspMiddleware(mux)
}
