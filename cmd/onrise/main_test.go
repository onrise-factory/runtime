package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onrise-factory/runtime/internal/csfs"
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
	if stderr.String() != usage {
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
	if stderr.String() != usage {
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

func writeValidTree(t *testing.T, dir string) {
	t.Helper()
	root := []byte("csfsVersion: \"0.1\"\n" +
		"name: test-factory\n" +
		"repositories:\n" +
		"  - owner: acme\n" +
		"    name: repo\n" +
		"agentDefaults:\n" +
		"  model: claude-sonnet-4-6\n" +
		"pipeline:\n" +
		"  agent: lead\n" +
		"  start:\n" +
		"    to: work\n" +
		"  stages:\n" +
		"    work:\n" +
		"      agent: lead\n" +
		"      prompt: Do the work.\n" +
		"      to: end\n")
	if err := os.WriteFile(filepath.Join(dir, "software-factory.yaml"), root, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "agents", "lead"), 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	agent := []byte("---\nrole: lead\n---\nLead agent.\n")
	if err := os.WriteFile(filepath.Join(dir, "agents", "lead", "agent.md"), agent, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
}

func TestRun_Validate_ValidTreeExitsZero(t *testing.T) {
	dir := t.TempDir()
	writeValidTree(t, dir)
	t.Setenv("ONRISE_HOME", t.TempDir())

	var stdout, stderr bytes.Buffer
	code := run([]string{"validate", dir}, &stdout, &stderr)

	if code != 0 {
		t.Errorf("exit code = %d, want 0", code)
	}
	if stderr.String() != "" {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
}

func TestRun_Validate_SupportedListsBothSupportedAndRejected(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"validate", "--supported"}, &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	if stderr.String() != "" {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}
	out := stdout.String()
	if !strings.Contains(out, "Supported:") || !strings.Contains(out, "Rejected:") {
		t.Fatalf("stdout = %q, want both Supported: and Rejected: headers", out)
	}
	for _, item := range csfs.SupportedSubset {
		if !strings.Contains(out, item.Name) {
			t.Errorf("stdout missing item %q", item.Name)
		}
	}
}

func TestRun_Validate_JSONFlagPrintsArray(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run([]string{"validate", "--supported", "--json"}, &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}

	var items []struct {
		Name      string `json:"name"`
		Supported bool   `json:"supported"`
		Field     string `json:"field"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &items); err != nil {
		t.Fatalf("Unmarshal: %v, stdout = %s", err, stdout.String())
	}
	if len(items) != len(csfs.SupportedSubset) {
		t.Fatalf("items = %d, want %d", len(items), len(csfs.SupportedSubset))
	}
	for i, item := range items {
		want := csfs.SupportedSubset[i]
		if item.Name != want.Name || item.Supported != want.Supported || item.Field != want.Field {
			t.Errorf("items[%d] = %+v, want %+v", i, item, want)
		}
	}
}
