package doctor

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// deadPid starts and reaps a short-lived child, returning its now-dead
// pid, which is guaranteed not to be reused within this test.
func deadPid(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatalf("run true: %v", err)
	}
	return cmd.Process.Pid
}

func TestCheckServer(t *testing.T) {
	tests := []struct {
		name      string
		content   func(t *testing.T) string // "" means no onrise.pid
		wantLevel Level
		wantHas   []string
	}{
		{"absent", func(t *testing.T) string { return "" }, OK, []string{"not running"}},
		{"live pid", func(t *testing.T) string {
			return `{"pid":` + strconv.Itoa(os.Getpid()) + `,"port":4242}`
		}, OK, []string{strconv.Itoa(os.Getpid()), "4242"}},
		{"stale pid", func(t *testing.T) string {
			return `{"pid":` + strconv.Itoa(deadPid(t)) + `,"port":4242}`
		}, WARN, nil},
		{"malformed", func(t *testing.T) string { return "not json" }, WARN, nil},
		{"missing port", func(t *testing.T) string {
			return `{"pid":` + strconv.Itoa(os.Getpid()) + `}`
		}, WARN, nil},
		{"port zero", func(t *testing.T) string {
			return `{"pid":` + strconv.Itoa(os.Getpid()) + `,"port":0}`
		}, WARN, nil},
		{"negative port", func(t *testing.T) string {
			return `{"pid":` + strconv.Itoa(os.Getpid()) + `,"port":-1}`
		}, WARN, nil},
		{"port out of range", func(t *testing.T) string {
			return `{"pid":` + strconv.Itoa(os.Getpid()) + `,"port":70000}`
		}, WARN, nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home := t.TempDir()
			if content := tt.content(t); content != "" {
				if err := os.WriteFile(filepath.Join(home, "onrise.pid"), []byte(content), 0o600); err != nil {
					t.Fatalf("WriteFile onrise.pid: %v", err)
				}
			}

			check := checkServer(home)

			if check.Level != tt.wantLevel {
				t.Fatalf("Level = %v, want %v (detail: %s)", check.Level, tt.wantLevel, check.Detail)
			}
			for _, want := range tt.wantHas {
				if !strings.Contains(check.Detail, want) {
					t.Errorf("Detail = %q, want it to contain %q", check.Detail, want)
				}
			}
			if check.Name != "server" {
				t.Errorf("Name = %q, want %q", check.Name, "server")
			}
		})
	}
}
