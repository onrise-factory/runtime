package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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

var keyPublicLinePattern = regexp.MustCompile(`^public key: [0-9a-f]{64}\nkey id: [0-9a-f]{64}\n$`)

func TestRun_KeyPublic(t *testing.T) {
	t.Setenv("ONRISE_HOME", t.TempDir())
	var stdout, stderr bytes.Buffer

	code := run([]string{"key", "public"}, &stdout, &stderr)

	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	if !keyPublicLinePattern.MatchString(stdout.String()) {
		t.Errorf("stdout = %q, want it to match %q", stdout.String(), keyPublicLinePattern.String())
	}
	if stderr.String() != "" {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
}

func TestRun_KeyPublicJSON(t *testing.T) {
	t.Setenv("ONRISE_HOME", t.TempDir())
	var stdout, stderr bytes.Buffer

	code := run([]string{"key", "public", "--json"}, &stdout, &stderr)

	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	if stderr.String() != "" {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}

	var out struct {
		PublicKey string `json:"publicKey"`
		KeyID     string `json:"keyId"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		t.Fatalf("stdout = %q is not valid JSON: %v", stdout.String(), err)
	}

	wantBytes, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("remarshal: %v", err)
	}
	if got := stdout.String(); got != string(wantBytes)+"\n" {
		t.Errorf("stdout = %q, want %q (fields publicKey then keyId)", got, string(wantBytes)+"\n")
	}
}

func TestRun_KeyPublic_RefusesWideMode(t *testing.T) {
	home := t.TempDir()
	keysDir := filepath.Join(home, "keys")
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		t.Fatalf("mkdir keys dir: %v", err)
	}
	keyPath := filepath.Join(keysDir, "ed25519")
	privKey := make([]byte, 64)
	if _, err := rand.Read(privKey); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	if err := os.WriteFile(keyPath, privKey, 0o644); err != nil { //nolint:gosec // test-only: deliberately wide mode, this test asserts the CLI refuses it
		t.Fatalf("write key file: %v", err)
	}

	t.Setenv("ONRISE_HOME", home)
	var stdout, stderr bytes.Buffer

	code := run([]string{"key", "public"}, &stdout, &stderr)

	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if stdout.String() != "" {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}

	resolved, err := filepath.EvalSymlinks(keyPath)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	wantStderr := "signer: key file " + resolved + " has mode 0644, want 0600 or narrower; fix it with: chmod 0600 " + resolved + "\n"
	if stderr.String() != wantStderr {
		t.Errorf("stderr = %q, want %q", stderr.String(), wantStderr)
	}
}

func TestRun_KeyPublic_CorruptKeyExitsOne(t *testing.T) {
	home := t.TempDir()
	keysDir := filepath.Join(home, "keys")
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		t.Fatalf("mkdir keys dir: %v", err)
	}
	keyPath := filepath.Join(keysDir, "ed25519")
	malformed := make([]byte, 64)
	if _, err := rand.Read(malformed); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}
	if err := os.WriteFile(keyPath, malformed, 0o600); err != nil {
		t.Fatalf("write malformed key file: %v", err)
	}

	t.Setenv("ONRISE_HOME", home)
	var stdout, stderr bytes.Buffer

	code := run([]string{"key", "public"}, &stdout, &stderr)

	if code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	if stdout.String() != "" {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	if stderr.String() == "" {
		t.Error("stderr = empty, want the corrupt-key refusal message")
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
