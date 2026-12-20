package doctor

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestCheckSRT_WARNWhenMissing(t *testing.T) {
	emptyPath(t)

	check := checkSRT(context.Background())

	if check.Level != WARN {
		t.Fatalf("Level = %v, want WARN (never FAIL for an optional tool)", check.Level)
	}
	if check.Detail == "" {
		t.Error("Detail = empty, want a hint")
	}
}

// installBareFakePath builds a fresh PATH directory containing only
// the named fake binaries, so dependencies not in names are absent.
func installBareFakePath(t *testing.T, binaries map[string]string) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range binaries {
		script := "#!/bin/sh\n" + body
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(script), 0o700); err != nil { //nolint:gosec // test fixture, not a secret
			t.Fatalf("write fake %s: %v", name, err)
		}
	}
	t.Setenv("PATH", dir)
}

func TestCheckSRT(t *testing.T) {
	srtOK := "echo 'srt version 1.0.0'\nexit 0\n"
	nodeOK := "exit 0\n"
	bwrapOK := "exit 0\n"

	tests := []struct {
		name      string
		binaries  map[string]string
		wantLevel Level
	}{
		{
			name: "installed with node and bwrap",
			binaries: map[string]string{
				"srt": srtOK, "node": nodeOK, "bwrap": bwrapOK,
			},
			wantLevel: OK,
		},
		{
			name: "installed, node missing",
			binaries: map[string]string{
				"srt": srtOK, "bwrap": bwrapOK,
			},
			wantLevel: WARN,
		},
		{
			name: "installed, bwrap missing",
			binaries: map[string]string{
				"srt": srtOK, "node": nodeOK,
			},
			wantLevel: WARN,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.name == "installed, bwrap missing" && runtime.GOOS != "linux" {
				t.Skip("bwrap is only required on linux")
			}
			installBareFakePath(t, tt.binaries)

			check := checkSRT(context.Background())

			if check.Level != tt.wantLevel {
				t.Errorf("Level = %v, want %v (detail: %s)", check.Level, tt.wantLevel, check.Detail)
			}
			if check.Name != "srt" {
				t.Errorf("Name = %q, want %q", check.Name, "srt")
			}
		})
	}
}
