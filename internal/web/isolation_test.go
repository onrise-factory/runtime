package web

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// moduleRoot walks up from this file's own directory until it finds a
// go.mod, so the test doesn't hard-code the repo's directory depth.
func moduleRoot(t *testing.T) string {
	t.Helper()

	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller(0) failed")
	}

	dir := filepath.Dir(file)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("no go.mod found above " + file)
		}
		dir = parent
	}
}

func TestIsolation_OnriseExcludesGallery(t *testing.T) {
	root := moduleRoot(t)

	cmd := exec.Command("go", "list", "-deps", "./cmd/onrise") //nolint:gosec // fixed argument list, no external input
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -deps ./cmd/onrise: %v", err)
	}

	if strings.Contains(string(out), "internal/web/gallery") {
		t.Errorf("cmd/onrise must not depend on internal/web/gallery, but go list -deps reports:\n%s", out)
	}
}

// TestIsolation_OnriseGalleryExcludesChromedp guards against chromedp (a
// test-only browser-automation dependency) leaking into the dev gallery
// binary through a gallery helper file that lacks a _test.go suffix.
func TestIsolation_OnriseGalleryExcludesChromedp(t *testing.T) {
	root := moduleRoot(t)

	cmd := exec.Command("go", "list", "-deps", "-tags", "dev", "./cmd/onrise-gallery") //nolint:gosec // fixed argument list, no external input
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list -deps -tags dev ./cmd/onrise-gallery: %v", err)
	}

	if strings.Contains(string(out), "github.com/chromedp") {
		t.Errorf("cmd/onrise-gallery must not depend on chromedp, but go list -deps reports:\n%s", out)
	}
}
