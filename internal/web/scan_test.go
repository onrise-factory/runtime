package web

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// forbiddenPatterns are markup constructs that would let a component bypass
// the gallery's strict CSP (no inline script/style, no event handlers, no
// data: URIs).
var forbiddenPatterns = map[string]*regexp.Regexp{
	"<script":   regexp.MustCompile(`<script`),
	"on*=":      regexp.MustCompile(`\son[a-zA-Z]+\s*=`),
	"style=":    regexp.MustCompile(`\sstyle\s*=`),
	"<style":    regexp.MustCompile(`<style`),
	"data: URI": regexp.MustCompile(`data:`),
}

func templFiles(t *testing.T) []string {
	t.Helper()

	var files []string
	err := filepath.WalkDir(".", func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(path, ".templ") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk internal/web: %v", err)
	}
	return files
}

func TestNoForbiddenPatterns(t *testing.T) {
	files := templFiles(t)
	if len(files) < 1 {
		t.Fatalf("expected at least 1 .templ file under internal/web, found 0 — glob is probably broken")
	}

	for _, path := range files {
		data, err := os.ReadFile(path) //nolint:gosec // path comes from WalkDir over the repo's own tree, not external input
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		for name, re := range forbiddenPatterns {
			if re.Match(data) {
				t.Errorf("%s: contains forbidden pattern %q", path, name)
			}
		}
	}
}

// customPropertyDecl matches a CSS custom-property declaration, capturing
// its name and raw value.
var customPropertyDecl = regexp.MustCompile(`(--[a-zA-Z0-9-]+)\s*:\s*([^;]*);`)

// customPropertiesWithDataURI returns the deduplicated set of custom
// property names declared in css whose value contains a data: URI.
func customPropertiesWithDataURI(css []byte) map[string]bool {
	names := map[string]bool{}
	for _, m := range customPropertyDecl.FindAllSubmatch(css, -1) {
		if strings.Contains(string(m[2]), "data:") {
			names[string(m[1])] = true
		}
	}
	return names
}

func TestNoForbiddenDataURIs_Vendored(t *testing.T) {
	vendoredCSS, err := os.ReadFile("static/vendor/basecoat/basecoat-mira.cdn.min.css")
	if err != nil {
		t.Fatalf("read vendored basecoat CSS: %v", err)
	}
	needsOverride := customPropertiesWithDataURI(vendoredCSS)
	if len(needsOverride) < 1 {
		t.Fatalf("expected at least 1 custom property with a data: URI in the vendored CSS, found 0 — regex is probably broken")
	}

	appCSS, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatalf("read static/app.css: %v", err)
	}

	for name := range needsOverride {
		declared := false
		for _, m := range customPropertyDecl.FindAllSubmatch(appCSS, -1) {
			if string(m[1]) != name {
				continue
			}
			declared = true
			if strings.Contains(string(m[2]), "data:") {
				t.Errorf("app.css redeclares %s with a data: URI; it must use a non-data: value", name)
			}
		}
		if !declared {
			t.Errorf("app.css does not redeclare %s, which the vendored CSS sets to a data: URI", name)
		}
	}
}
