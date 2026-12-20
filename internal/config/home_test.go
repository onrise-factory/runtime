package config

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveHome_PrefersExplicitOverEnv(t *testing.T) {
	t.Setenv("ONRISE_HOME", "/from/env")

	got, err := resolveHome("explicit")
	if err != nil {
		t.Fatalf("resolveHome: %v", err)
	}
	if got != "explicit" {
		t.Errorf("resolveHome(%q) = %q, want %q", "explicit", got, "explicit")
	}
}

func TestResolveHome_FallsBackToEnvThenUserHome(t *testing.T) {
	t.Setenv("ONRISE_HOME", "/from/env")

	got, err := resolveHome("")
	if err != nil {
		t.Fatalf("resolveHome: %v", err)
	}
	if got != "/from/env" {
		t.Errorf("resolveHome(\"\") = %q, want %q", got, "/from/env")
	}

	t.Setenv("ONRISE_HOME", "")
	home, herr := os.UserHomeDir()
	if herr != nil {
		t.Fatalf("os.UserHomeDir: %v", herr)
	}
	want := filepath.Join(home, ".onrise")

	got, err = resolveHome("")
	if err != nil {
		t.Fatalf("resolveHome: %v", err)
	}
	if got != want {
		t.Errorf("resolveHome(\"\") = %q, want %q", got, want)
	}
}

func TestEnsureDir_CreatesMissingAt0700(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "onrise-home")

	if err := ensureDir(dir, slog.Default()); err != nil {
		t.Fatalf("ensureDir: %v", err)
	}

	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat %s: %v", dir, err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Errorf("mode = %o, want %o", got, 0o700)
	}
}

func TestEnsureDir_TightensWiderExistingDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // deliberately wide: this test asserts ensureDir tightens it back to 0700
		t.Fatalf("chmod: %v", err)
	}

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))

	if err := ensureDir(dir, logger); err != nil {
		t.Fatalf("ensureDir: %v", err)
	}

	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat %s: %v", dir, err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Errorf("mode = %o, want %o", got, 0o700)
	}

	if warnCount := strings.Count(buf.String(), "level=WARN"); warnCount != 1 {
		t.Errorf("warning count = %d, want 1; output: %s", warnCount, buf.String())
	}
}
