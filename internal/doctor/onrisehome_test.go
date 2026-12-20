package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckOnriseHome_OKWhenModesAreNarrow(t *testing.T) {
	home := t.TempDir()
	if err := os.Chmod(home, 0o700); err != nil {
		t.Fatalf("Chmod home: %v", err)
	}
	keysDir := filepath.Join(home, "keys")
	if err := os.Mkdir(keysDir, 0o700); err != nil {
		t.Fatalf("Mkdir keys: %v", err)
	}
	if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile config.yaml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(keysDir, "ed25519"), []byte("x"), 0o600); err != nil {
		t.Fatalf("WriteFile ed25519: %v", err)
	}

	check := checkOnriseHome(home)

	if check.Level != OK {
		t.Fatalf("Level = %v, want OK (detail: %s)", check.Level, check.Detail)
	}
	if check.Name != "onrise_home" {
		t.Errorf("Name = %q, want %q", check.Name, "onrise_home")
	}
}

func TestCheckOnriseHome_OKWhenFreshAndEmpty(t *testing.T) {
	home := t.TempDir()
	if err := os.Chmod(home, 0o700); err != nil {
		t.Fatalf("Chmod home: %v", err)
	}

	check := checkOnriseHome(home)

	if check.Level != OK {
		t.Fatalf("Level = %v, want OK for a fresh empty home (detail: %s)", check.Level, check.Detail)
	}
}

func TestCheckOnriseHome_FAILCases(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T) string
	}{
		{
			name: "missing",
			setup: func(t *testing.T) string {
				return filepath.Join(t.TempDir(), "does-not-exist")
			},
		},
		{
			name: "home too wide",
			setup: func(t *testing.T) string {
				home := t.TempDir()
				if err := os.Chmod(home, 0o755); err != nil {
					t.Fatalf("Chmod: %v", err)
				}
				return home
			},
		},
		{
			name: "config.yaml too wide",
			setup: func(t *testing.T) string {
				home := t.TempDir()
				if err := os.Chmod(home, 0o700); err != nil {
					t.Fatalf("Chmod: %v", err)
				}
				if err := os.WriteFile(filepath.Join(home, "config.yaml"), []byte("x"), 0o644); err != nil {
					t.Fatalf("WriteFile: %v", err)
				}
				return home
			},
		},
		{
			name: "keys dir too wide",
			setup: func(t *testing.T) string {
				home := t.TempDir()
				if err := os.Chmod(home, 0o700); err != nil {
					t.Fatalf("Chmod: %v", err)
				}
				if err := os.Mkdir(filepath.Join(home, "keys"), 0o750); err != nil {
					t.Fatalf("Mkdir: %v", err)
				}
				return home
			},
		},
		{
			name: "keys/ed25519 too wide",
			setup: func(t *testing.T) string {
				home := t.TempDir()
				if err := os.Chmod(home, 0o700); err != nil {
					t.Fatalf("Chmod: %v", err)
				}
				keysDir := filepath.Join(home, "keys")
				if err := os.Mkdir(keysDir, 0o700); err != nil {
					t.Fatalf("Mkdir: %v", err)
				}
				if err := os.WriteFile(filepath.Join(keysDir, "ed25519"), []byte("x"), 0o640); err != nil {
					t.Fatalf("WriteFile: %v", err)
				}
				return home
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := tt.setup(t)

			check := checkOnriseHome(home)

			if check.Level != FAIL {
				t.Fatalf("Level = %v, want FAIL (detail: %s)", check.Level, check.Detail)
			}
			if !strings.Contains(check.Detail, "chmod") && !strings.Contains(check.Detail, "run") {
				t.Errorf("Detail = %q, want a fix hint", check.Detail)
			}
		})
	}
}
