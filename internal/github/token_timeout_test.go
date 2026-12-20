package github

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestDefaultGHAuthToken_BoundsTheSubprocess proves defaultGHAuthToken
// cannot hang forever on a stuck or interactive `gh`, even when the
// caller's own ctx (as New(context.Background(), ...) would pass) carries
// no deadline of its own. It substitutes a fake "gh" on PATH that sleeps
// far longer than the configured bound, and shortens that bound for the
// duration of the test so the test itself stays fast.
func TestDefaultGHAuthToken_BoundsTheSubprocess(t *testing.T) {
	dir := t.TempDir()
	ghPath := filepath.Join(dir, "gh")
	script := "#!/bin/sh\nexec sleep 5\n"
	if err := os.WriteFile(ghPath, []byte(script), 0o755); err != nil { //nolint:gosec // test fixture executable; 0o755 is required so exec can run it
		t.Fatalf("write fake gh: %v", err)
	}

	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	original := ghAuthTokenTimeout
	ghAuthTokenTimeout = 100 * time.Millisecond
	t.Cleanup(func() { ghAuthTokenTimeout = original })

	start := time.Now()
	_, err := defaultGHAuthToken(context.Background())
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("defaultGHAuthToken() returned nil error, want one from the bounded subprocess being killed")
	}
	if elapsed > 2*time.Second {
		t.Fatalf("defaultGHAuthToken() took %v, want it bounded well under the fake gh's 5s sleep", elapsed)
	}
}
