//go:build srtstartup

package srt

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSRTStartupProof(t *testing.T) {
	const marker = "ONRISE_SRT_STARTUP_OK"
	version, err := exec.Command("srt", "--version").CombinedOutput()
	if err != nil {
		t.Fatalf("srt version: %v: %s", err, version)
	}
	if strings.TrimSpace(string(version)) != "0.0.84" {
		t.Fatalf("srt version = %q, want 0.0.84", strings.TrimSpace(string(version)))
	}
	workHome, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	workDir := filepath.Join(workHome, "worktrees", "startup-proof")
	if err := os.MkdirAll(workDir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ONRISE_HOME", workHome)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(workHome, "claude-config"))
	settingsPath, err := WriteSettings(workHome, "startup-proof", workDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("OS=%s arch=%s srt_version=%s settings_path=%s", runtime.GOOS, runtime.GOARCH, strings.TrimSpace(string(version)), settingsPath)
	out, err := exec.Command("srt", "--settings", settingsPath, "--", "node", "-e", "process.stdout.write('"+marker+"\\n')").CombinedOutput()
	if err != nil {
		t.Fatalf("srt startup failed: %v: %s", err, out)
	}
	if strings.TrimSpace(string(out)) != marker {
		t.Fatalf("srt startup output = %q, want marker %q", out, marker)
	}
	t.Logf("startup_proof=%s", marker)
}
