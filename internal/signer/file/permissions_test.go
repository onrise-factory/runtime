package file_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/onrise-factory/runtime/internal/signer/file"
)

func TestFileSigner_RefusesWideFileMode(t *testing.T) {
	home := t.TempDir()
	writeSentinelKey(t, home)
	keyPath := filepath.Join(home, "keys", "ed25519")
	if err := os.Chmod(keyPath, 0o644); err != nil { //nolint:gosec // deliberately wide: this test asserts New refuses it
		t.Fatalf("chmod: %v", err)
	}

	_, err := file.New(file.WithHome(home))
	if err == nil {
		t.Fatal("New: want error for a key file with mode 0644, got nil")
	}

	var wideMode *file.WideModeError
	if !errors.As(err, &wideMode) {
		t.Fatalf("error = %v, want *file.WideModeError", err)
	}
	if wideMode.Kind != "file" {
		t.Errorf("Kind = %q, want %q", wideMode.Kind, "file")
	}
	if wideMode.Mode != 0o644 {
		t.Errorf("Mode = %o, want %o", wideMode.Mode, 0o644)
	}
	if wideMode.Want != 0o600 {
		t.Errorf("Want = %o, want %o", wideMode.Want, 0o600)
	}

	resolved, rerr := filepath.EvalSymlinks(keyPath)
	if rerr != nil {
		t.Fatalf("EvalSymlinks: %v", rerr)
	}
	wantMsg := "signer: key file " + resolved + " has mode 0644, want 0600 or narrower; fix it with: chmod 0600 " + resolved
	if err.Error() != wantMsg {
		t.Errorf("error = %q, want %q", err.Error(), wantMsg)
	}
}

func TestFileSigner_RefusesWideDirMode(t *testing.T) {
	home := t.TempDir()
	writeSentinelKey(t, home)
	keysDir := filepath.Join(home, "keys")
	if err := os.Chmod(keysDir, 0o755); err != nil { //nolint:gosec // deliberately wide: this test asserts New refuses it
		t.Fatalf("chmod: %v", err)
	}

	_, err := file.New(file.WithHome(home))
	if err == nil {
		t.Fatal("New: want error for a keys directory with mode 0755, got nil")
	}

	var wideMode *file.WideModeError
	if !errors.As(err, &wideMode) {
		t.Fatalf("error = %v, want *file.WideModeError", err)
	}
	if wideMode.Kind != "directory" {
		t.Errorf("Kind = %q, want %q", wideMode.Kind, "directory")
	}
	if wideMode.Mode != 0o755 {
		t.Errorf("Mode = %o, want %o", wideMode.Mode, 0o755)
	}
	if wideMode.Want != 0o700 {
		t.Errorf("Want = %o, want %o", wideMode.Want, 0o700)
	}

	resolved, rerr := filepath.EvalSymlinks(keysDir)
	if rerr != nil {
		t.Fatalf("EvalSymlinks: %v", rerr)
	}
	wantMsg := "signer: key directory " + resolved + " has mode 0755, want 0700 or narrower; fix it with: chmod 0700 " + resolved
	if err.Error() != wantMsg {
		t.Errorf("error = %q, want %q", err.Error(), wantMsg)
	}
}
