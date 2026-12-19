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
