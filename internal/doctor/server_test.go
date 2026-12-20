package doctor

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestCheckServer_OKNotRunningWhenPidFileAbsent(t *testing.T) {
	home := t.TempDir()

	check := checkServer(home)

	if check.Level != OK {
		t.Fatalf("Level = %v, want OK (detail: %s)", check.Level, check.Detail)
	}
	if !strings.Contains(check.Detail, "not running") {
		t.Errorf("Detail = %q, want it to contain %q", check.Detail, "not running")
	}
	if check.Name != "server" {
		t.Errorf("Name = %q, want %q", check.Name, "server")
	}
}

func TestCheckServer_OKWhenPidIsLive(t *testing.T) {
	home := t.TempDir()
	pid := os.Getpid()
	data := `{"pid":` + strconv.Itoa(pid) + `,"port":4242}`
	if err := os.WriteFile(filepath.Join(home, "onrise.pid"), []byte(data), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	check := checkServer(home)

	if check.Level != OK {
		t.Fatalf("Level = %v, want OK (detail: %s)", check.Level, check.Detail)
	}
	if !strings.Contains(check.Detail, strconv.Itoa(pid)) || !strings.Contains(check.Detail, "4242") {
		t.Errorf("Detail = %q, want it to contain pid %d and port 4242", check.Detail, pid)
	}
}

func TestCheckServer_WARNWhenPidIsStale(t *testing.T) {
	home := t.TempDir()

	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatalf("run true: %v", err)
	}
	deadPid := cmd.Process.Pid

	data := `{"pid":` + strconv.Itoa(deadPid) + `,"port":4242}`
	if err := os.WriteFile(filepath.Join(home, "onrise.pid"), []byte(data), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	check := checkServer(home)

	if check.Level != WARN {
		t.Fatalf("Level = %v, want WARN (detail: %s)", check.Level, check.Detail)
	}
	if check.Detail == "" {
		t.Error("Detail = empty, want a fix hint")
	}
}

func TestCheckServer_WARNWhenPidFileIsMalformed(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "onrise.pid"), []byte("not json"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	check := checkServer(home)

	if check.Level != WARN {
		t.Fatalf("Level = %v, want WARN (detail: %s)", check.Level, check.Detail)
	}
}
