package main

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestRun_Version(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run([]string{"--version"}, &stdout, &stderr)

	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	if stdout.String() != "onrise dev\n" {
		t.Errorf("stdout = %q, want %q", stdout.String(), "onrise dev\n")
	}
	if stderr.String() != "" {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
}

func TestRun_NoArgs(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run(nil, &stdout, &stderr)

	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if stdout.String() != "" {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	if stderr.String() != "usage: onrise --version\n" {
		t.Errorf("stderr = %q, want usage message", stderr.String())
	}
}

func TestRun_UnknownArgs(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run([]string{"foo"}, &stdout, &stderr)

	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if stdout.String() != "" {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	if stderr.String() != "usage: onrise --version\n" {
		t.Errorf("stderr = %q, want usage message", stderr.String())
	}
}

func TestBuild_VersionLdflags(t *testing.T) {
	binPath := filepath.Join(t.TempDir(), "onrise")

	buildCmd := exec.Command("go", "build", "-ldflags", "-X main.version=v0.0.1", "-o", binPath, ".")
	buildCmd.Dir = "."
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build failed: %v\n%s", err, out)
	}

	runCmd := exec.Command(binPath, "--version")
	out, err := runCmd.Output()
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if string(out) != "onrise v0.0.1\n" {
		t.Errorf("output = %q, want %q", string(out), "onrise v0.0.1\n")
	}
}
