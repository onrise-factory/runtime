package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// chmodFixture sets path's mode for a test fixture. Both narrow and
// deliberately wide modes are under test here, so this is never a
// real security control.
func chmodFixture(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil { //nolint:gosec // test fixture: the mode under test, narrow or deliberately wide
		t.Fatalf("Chmod %s: %v", path, err)
	}
}

func mkdirFixture(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Mkdir(path, mode); err != nil { //nolint:gosec // test fixture: the mode under test, narrow or deliberately wide
		t.Fatalf("Mkdir %s: %v", path, err)
	}
}

func writeFileFixture(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte("x"), mode); err != nil { //nolint:gosec // test fixture: the mode under test, narrow or deliberately wide
		t.Fatalf("WriteFile %s: %v", path, err)
	}
}

func TestCheckOnriseHome(t *testing.T) {
	tests := []struct {
		name      string
		setup     func(t *testing.T) string // returns home
		wantLevel Level
	}{
		{
			name: "narrow modes throughout",
			setup: func(t *testing.T) string {
				home := t.TempDir()
				chmodFixture(t, home, 0o700)
				keysDir := filepath.Join(home, "keys")
				mkdirFixture(t, keysDir, 0o700)
				writeFileFixture(t, filepath.Join(home, "config.yaml"), 0o600)
				writeFileFixture(t, filepath.Join(keysDir, "ed25519"), 0o600)
				return home
			},
			wantLevel: OK,
		},
		{
			name: "fresh and empty",
			setup: func(t *testing.T) string {
				home := t.TempDir()
				chmodFixture(t, home, 0o700)
				return home
			},
			wantLevel: OK,
		},
		{
			name: "missing",
			setup: func(t *testing.T) string {
				return filepath.Join(t.TempDir(), "does-not-exist")
			},
			wantLevel: FAIL,
		},
		{
			name: "home too wide",
			setup: func(t *testing.T) string {
				home := t.TempDir()
				chmodFixture(t, home, 0o755)
				return home
			},
			wantLevel: FAIL,
		},
		{
			name: "config.yaml too wide",
			setup: func(t *testing.T) string {
				home := t.TempDir()
				chmodFixture(t, home, 0o700)
				writeFileFixture(t, filepath.Join(home, "config.yaml"), 0o644)
				return home
			},
			wantLevel: FAIL,
		},
		{
			name: "keys dir too wide",
			setup: func(t *testing.T) string {
				home := t.TempDir()
				chmodFixture(t, home, 0o700)
				mkdirFixture(t, filepath.Join(home, "keys"), 0o750)
				return home
			},
			wantLevel: FAIL,
		},
		{
			name: "keys/ed25519 too wide",
			setup: func(t *testing.T) string {
				home := t.TempDir()
				chmodFixture(t, home, 0o700)
				keysDir := filepath.Join(home, "keys")
				mkdirFixture(t, keysDir, 0o700)
				writeFileFixture(t, filepath.Join(keysDir, "ed25519"), 0o640)
				return home
			},
			wantLevel: FAIL,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := tt.setup(t)

			check := checkOnriseHome(home)

			if check.Level != tt.wantLevel {
				t.Fatalf("Level = %v, want %v (detail: %s)", check.Level, tt.wantLevel, check.Detail)
			}
			if check.Name != "onrise_home" {
				t.Errorf("Name = %q, want %q", check.Name, "onrise_home")
			}
			if tt.wantLevel != FAIL {
				return
			}
			if !strings.Contains(check.Detail, "chmod") && !strings.Contains(check.Detail, "run") {
				t.Errorf("Detail = %q, want a fix hint", check.Detail)
			}
		})
	}
}
