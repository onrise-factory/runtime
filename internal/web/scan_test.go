package web

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/onrise-factory/runtime/internal/web/static"
)

// forbiddenPatterns are markup constructs that would let a component bypass
// the gallery's strict CSP (no inline style, no event handlers, no data:
// URIs). Inline <script> is checked separately by hasInlineScript, since a
// <script src="..."> tag loading a same-origin file is allowed under the
// CSP's default-src 'self' and is how AppShell loads its own scripts.
var forbiddenPatterns = map[string]*regexp.Regexp{
	"on*=":      regexp.MustCompile(`(?i)\son[a-zA-Z]+\s*=`),
	"style=":    regexp.MustCompile(`(?i)\sstyle\s*=`),
	"<style":    regexp.MustCompile(`(?i)<style`),
	"data: URI": regexp.MustCompile(`(?i)data:`),
}

// scriptTag matches a <script> element, capturing its attributes and body.
var scriptTag = regexp.MustCompile(`(?is)<script\b([^>]*)>(.*?)</script>`)

// srcAttr matches a real src attribute: it requires a word boundary before
// "src", so it does not match an unrelated attribute like data-src that
// merely contains "src=" as a substring.
var srcAttr = regexp.MustCompile(`(?i)(?:^|\s)src\s*=`)

// hasInlineScript reports whether data contains a <script> tag that is not
// a bare same-origin "src" reference: either it has no src attribute, or
// it has a non-whitespace body alongside one.
func hasInlineScript(data []byte) bool {
	for _, m := range scriptTag.FindAllSubmatch(data, -1) {
		attrs, body := string(m[1]), string(m[2])
		if !srcAttr.MatchString(attrs) || strings.TrimSpace(body) != "" {
			return true
		}
	}
	return false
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

// TestForbiddenPatterns_CaseInsensitive pins that an uppercase or
// mixed-case bypass of each forbidden construct is still caught: HTML
// attribute and element names are case-insensitive, so a scan that only
// matches lowercase would miss ONCLICK=, STYLE=, <STYLE> or DATA:.
func TestForbiddenPatterns_CaseInsensitive(t *testing.T) {
	cases := []struct {
		name   string
		markup string
	}{
		{"on*=", `<button ONCLICK="doThing()">`},
		{"style=", `<div STYLE="color:red">`},
		{"<style", `<STYLE>body{color:red}</STYLE>`},
		{"data: URI", `<img src="DATA:image/svg+xml,x">`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !forbiddenPatterns[tc.name].MatchString(tc.markup) {
				t.Errorf("forbiddenPatterns[%q] did not match uppercase bypass %q", tc.name, tc.markup)
			}
		})
	}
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
		if hasInlineScript(data) {
			t.Errorf("%s: contains an inline <script> (a <script src=\"...\"> tag with no body is allowed)", path)
		}
	}
}

func TestHasInlineScript(t *testing.T) {
	cases := []struct {
		name   string
		markup string
		want   bool
	}{
		{"external src, empty body", `<script src="/static/app.js"></script>`, false},
		{"external src, whitespace body", "<script src=\"/static/app.js\">\n\t</script>", false},
		{"no src, inline body", `<script>alert(1)</script>`, true},
		{"no src, empty body", `<script></script>`, true},
		{"src plus inline body", `<script src="/static/app.js">alert(1)</script>`, true},
		{"data-src is not a real src attribute", `<script data-src="/static/app.js"></script>`, true},
		{"uppercase SRC attribute is still a real src", `<script SRC="/static/app.js"></script>`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := hasInlineScript([]byte(tc.markup)); got != tc.want {
				t.Errorf("hasInlineScript(%q) = %v, want %v", tc.markup, got, tc.want)
			}
		})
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

// overrideValueRe matches a root-absolute, local SVG url(), optionally
// quoted, with nothing else in the value. RE2 has no backreferences, so
// the optional quote is matched on each side independently rather than
// required to match itself.
var overrideValueRe = regexp.MustCompile(`(?i)^url\(['"]?(/static/[^'")]+\.svg)['"]?\)$`)

// validOverrideValue reports whether value is a root-absolute, local SVG
// url() — the only form allowed to override one of Basecoat's data: URI
// custom properties under the CSP's default-src 'self' — and if so, the
// /static/-rooted path it references.
func validOverrideValue(value string) (path string, ok bool) {
	m := overrideValueRe.FindStringSubmatch(strings.TrimSpace(value))
	if m == nil {
		return "", false
	}
	return m[1], true
}

func TestValidOverrideValue(t *testing.T) {
	cases := []struct {
		name  string
		value string
		want  bool
	}{
		{"root-absolute local svg", `url(/static/icons/chevron-down-light.svg)`, true},
		{"quoted root-absolute local svg", `url("/static/icons/chevron-down-light.svg")`, true},
		{"data URI", `url(data:image/svg+xml;utf8,<svg/>)`, false},
		{"remote URL", `url(https://example.com/icon.svg)`, false},
		{"relative path, not root-absolute", `url(icons/chevron-down-light.svg)`, false},
		{"non-url value", `none`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, ok := validOverrideValue(tc.value); ok != tc.want {
				t.Errorf("validOverrideValue(%q) ok = %v, want %v", tc.value, ok, tc.want)
			}
		})
	}
}

// cssRule matches a flat (non-nested) CSS rule: a selector followed by a
// brace-delimited declaration block containing no further braces. That
// covers top-level blocks such as :root{...} and .dark{...} regardless
// of what unrelated @media/@supports wrapper surrounds them elsewhere in
// the file, without needing a full CSS parser.
var cssRule = regexp.MustCompile(`([^{}]+)\{([^{}]*)\}`)

// cssComment matches a /* ... */ comment, so it can be stripped before a
// captured selector is compared — app.css has comments ahead of :root
// and .dark that the minified vendored CSS does not, and without this
// the two would never compare equal.
var cssComment = regexp.MustCompile(`(?s)/\*.*?\*/`)

// propertyDecl is one declaration of a custom property, together with
// the selector of the flat rule it was found in.
type propertyDecl struct {
	selector string
	value    string
}

// declarationsOf returns every declaration of the custom property name
// across css's flat (non-nested) rules, in file order.
func declarationsOf(css []byte, name string) []propertyDecl {
	var decls []propertyDecl
	for _, m := range cssRule.FindAllSubmatch(css, -1) {
		selector := strings.TrimSpace(string(cssComment.ReplaceAll(m[1], nil)))
		for _, cm := range customPropertyDecl.FindAllSubmatch(m[2], -1) {
			if string(cm[1]) == name {
				decls = append(decls, propertyDecl{selector: selector, value: string(cm[2])})
			}
		}
	}
	return decls
}

// missingOverrideSelectors returns, for the custom property name, every
// selector (e.g. ":root", ".dark") under which vendoredCSS declares name
// with a data: URI but appCSS has no valid root-absolute local SVG
// override for name under that same selector — so a dark-mode-only
// override can go missing without a light-only check ever catching it.
func missingOverrideSelectors(vendoredCSS, appCSS []byte, name string) []string {
	needed := map[string]bool{}
	for _, d := range declarationsOf(vendoredCSS, name) {
		if strings.Contains(d.value, "data:") {
			needed[d.selector] = true
		}
	}
	have := map[string]bool{}
	for _, d := range declarationsOf(appCSS, name) {
		if _, ok := validOverrideValue(d.value); ok {
			have[d.selector] = true
		}
	}
	var missing []string
	for selector := range needed {
		if !have[selector] {
			missing = append(missing, selector)
		}
	}
	sort.Strings(missing)
	return missing
}

func TestMissingOverrideSelectors(t *testing.T) {
	vendored := []byte(`:root{--icon: url('data:image/svg+xml;utf8,<svg/>');}.dark{--icon: url('data:image/svg+xml;utf8,<svg/>');}`)

	t.Run("both overridden", func(t *testing.T) {
		app := []byte(`:root{--icon: url(/static/icons/a.svg);}.dark{--icon: url(/static/icons/b.svg);}`)
		if got := missingOverrideSelectors(vendored, app, "--icon"); len(got) != 0 {
			t.Errorf("missingOverrideSelectors() = %v, want none", got)
		}
	})

	t.Run("missing dark override is caught", func(t *testing.T) {
		app := []byte(`:root{--icon: url(/static/icons/a.svg);}`)
		got := missingOverrideSelectors(vendored, app, "--icon")
		if len(got) != 1 || got[0] != ".dark" {
			t.Errorf("missingOverrideSelectors() = %v, want [.dark]", got)
		}
	})

	t.Run("missing light override is caught", func(t *testing.T) {
		app := []byte(`.dark{--icon: url(/static/icons/b.svg);}`)
		got := missingOverrideSelectors(vendored, app, "--icon")
		if len(got) != 1 || got[0] != ":root" {
			t.Errorf("missingOverrideSelectors() = %v, want [:root]", got)
		}
	})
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
		// Every selector context (e.g. :root, .dark) where the vendored
		// CSS sets name to a data: URI needs its own override in
		// app.css under that same selector — a missing .dark override
		// cannot be masked by a present :root one, or vice versa.
		for _, selector := range missingOverrideSelectors(vendoredCSS, appCSS, name) {
			t.Errorf("app.css does not override %s under selector %s, which the vendored CSS sets to a data: URI there", name, selector)
		}

		for _, d := range declarationsOf(appCSS, name) {
			path, ok := validOverrideValue(d.value)
			if !ok {
				t.Errorf("app.css overrides %s under %s with %q; it must be a root-absolute local SVG url(), e.g. url(/static/icons/name.svg)", name, d.selector, d.value)
				continue
			}
			rel := strings.TrimPrefix(path, "/static/")
			if _, err := static.Files.ReadFile(rel); err != nil {
				t.Errorf("app.css overrides %s under %s with %q, but %s is not embedded: %v", name, d.selector, d.value, rel, err)
			}
		}
	}
}
