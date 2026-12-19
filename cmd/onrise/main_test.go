package main

import (
	"bytes"
	"errors"
	"os/exec"
	"path/filepath"
	"testing"
)

type failingWriter struct{}

func (failingWriter) Write(p []byte) (int, error) {
	return 0, errors.New("write failed")
}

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

func TestRun_VersionWriteFailure(t *testing.T) {
	var errOut bytes.Buffer

	code := run([]string{"--version"}, failingWriter{}, &errOut)

	if code != 1 {
		t.Errorf("exit code = %d, want 1", code)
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

	buildCmd := exec.Command("go", "build", "-ldflags", "-X main.version=v0.0.1", "-o", binPath, ".") //nolint:gosec // test-only: fixed args plus a t.TempDir() path, no attacker-controlled input
	buildCmd.Dir = "."
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build failed: %v\n%s", err, out)
	}

	runCmd := exec.Command(binPath, "--version") //nolint:gosec // test-only: binPath is the binary this test just built under t.TempDir()
	out, err := runCmd.Output()
	if err != nil {
		t.Fatalf("run failed: %v", err)
	}
	if string(out) != "onrise v0.0.1\n" {
		t.Errorf("output = %q, want %q", string(out), "onrise v0.0.1\n")
	}
}
