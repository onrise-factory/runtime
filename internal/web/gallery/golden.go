package gallery

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite golden files")

// assertGolden compares got against the golden file at path. With -update
// it (re)writes the golden file and skips the test instead of reporting a
// false failure. On mismatch it writes got next to path as "<path>.got" and
// fails with a line-by-line diff.
func assertGolden(t *testing.T, path string, got []byte) {
	t.Helper()

	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // golden testdata directory, not world-writable config
			t.Fatalf("create golden dir for %s: %v", path, err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil { //nolint:gosec // path is built from the hand-written registry, never from test input
			t.Fatalf("write golden file %s: %v", path, err)
		}
		t.Skip("golden file updated")
		return
	}

	want, err := os.ReadFile(path) //nolint:gosec // path is built from the hand-written registry, never from test input
	if err != nil {
		t.Fatalf("read golden file %s: %v (run with -update to create it)", path, err)
	}

	if bytes.Equal(want, got) {
		return
	}

	gotPath := path + ".got"
	if writeErr := os.WriteFile(gotPath, got, 0o644); writeErr != nil { //nolint:gosec // path is built from the hand-written registry, never from test input
		t.Fatalf("write %s: %v", gotPath, writeErr)
	}
	t.Errorf("golden mismatch for %s (actual output written to %s)\n%s", path, gotPath, diffLines(string(want), string(got)))
}

// diffLines renders a minimal line-by-line diff between want and got.
func diffLines(want, got string) string {
	wantLines := strings.Split(want, "\n")
	gotLines := strings.Split(got, "\n")

	max := len(wantLines)
	if len(gotLines) > max {
		max = len(gotLines)
	}

	var b strings.Builder
	for i := 0; i < max; i++ {
		var w, g string
		if i < len(wantLines) {
			w = wantLines[i]
		}
		if i < len(gotLines) {
			g = gotLines[i]
		}
		if w != g {
			fmt.Fprintf(&b, "-%s\n+%s\n", w, g)
		}
	}
	return b.String()
}
