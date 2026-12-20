package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoad_CreatesDefaultsWhenMissing(t *testing.T) {
	dir := t.TempDir()

	store, err := Load(WithHome(dir))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	theme, err := store.Theme()
	if err != nil {
		t.Fatalf("Theme: %v", err)
	}
	if theme.ID != ThemeOnrise || theme.Mode != ModeSystem {
		t.Errorf("Theme = %+v, want {ID: %q, Mode: %q}", theme, ThemeOnrise, ModeSystem)
	}

	if _, err := os.Stat(filepath.Join(dir, "config.yaml")); err != nil {
		t.Errorf("config.yaml not created: %v", err)
	}
}

func TestLoad_ReadsExistingConfig(t *testing.T) {
	dir := t.TempDir()
	seed := []byte("theme:\n  id: onrise\n  mode: dark\n")
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), seed, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	store, err := Load(WithHome(dir))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	theme, err := store.Theme()
	if err != nil {
		t.Fatalf("Theme: %v", err)
	}
	if theme.ID != ThemeOnrise || theme.Mode != ModeDark {
		t.Errorf("Theme = %+v, want {ID: %q, Mode: %q}", theme, ThemeOnrise, ModeDark)
	}

	got, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != string(seed) {
		t.Errorf("config.yaml was overwritten: got %q, want %q", got, seed)
	}
}

func TestLoad_ParseErrorNamesFileAndWraps(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("theme: [not-a-mapping"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	_, err := Load(WithHome(dir))
	if err == nil {
		t.Fatal("Load: want error, got nil")
	}
	if !strings.Contains(err.Error(), path) {
		t.Errorf("Load error %q does not name file path %q", err.Error(), path)
	}
	if errors.Unwrap(err) == nil {
		t.Errorf("Load error %v does not wrap an underlying error", err)
	}
}

func TestConfigFile_Permissions(t *testing.T) {
	dir := t.TempDir()

	if _, err := Load(WithHome(dir)); err != nil {
		t.Fatalf("Load: %v", err)
	}

	homeInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("Stat home: %v", err)
	}
	if perm := homeInfo.Mode().Perm(); perm != 0o700 {
		t.Errorf("home dir perm = %o, want %o", perm, 0o700)
	}

	fileInfo, err := os.Stat(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatalf("Stat config.yaml: %v", err)
	}
	if perm := fileInfo.Mode().Perm(); perm != 0o600 {
		t.Errorf("config.yaml perm = %o, want %o", perm, 0o600)
	}
}
