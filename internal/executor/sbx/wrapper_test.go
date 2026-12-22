package sbx

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// buildWrapperFixture builds the real-sbx test wrapper and a trivial fake
// target for it to forward to, so its fail-closed logic can be exercised
// without touching the real sbx.
func buildWrapperFixture(t *testing.T) (wrapperBin, fakeTarget, stateFile string) {
	t.Helper()
	dir := t.TempDir()
	wrapperBin = filepath.Join(dir, "wrapper")
	out, err := exec.Command("go", "build", "-o", wrapperBin, "./testdata/realagentwrapper").CombinedOutput() //nolint:gosec // fixed test fixture build
	if err != nil {
		t.Fatalf("build wrapper: %v: %s", err, out)
	}
	fakeTarget = filepath.Join(dir, "faketarget")
	if err := os.WriteFile(fakeTarget, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil { //nolint:gosec // test fixture under t.TempDir()
		t.Fatal(err)
	}
	stateFile = filepath.Join(dir, "state.json")
	if err := os.WriteFile(stateFile, []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	return wrapperBin, fakeTarget, stateFile
}

func runWrapperFixture(t *testing.T, wrapperBin, fakeTarget, stateFile string, args ...string) ([]byte, error) {
	t.Helper()
	cmd := exec.Command(wrapperBin, args...) //nolint:gosec // fixed test binary, fixed argv
	cmd.Env = append(os.Environ(), "REALSBX_PATH="+fakeTarget, "REALSBX_STATE="+stateFile)
	return cmd.CombinedOutput()
}

func recordedNames(t *testing.T, stateFile string) []string {
	t.Helper()
	data, err := os.ReadFile(stateFile) //nolint:gosec // test-owned state file under t.TempDir()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	if err := json.Unmarshal(data, &names); err != nil {
		t.Fatal(err)
	}
	return names
}

// TestRealAgentWrapperFailsClosed exercises the wrapper's recording and
// argument-shape rules against a fake target, never the real sbx.
func TestRealAgentWrapperFailsClosed(t *testing.T) {
	wrapperBin, fakeTarget, stateFile := buildWrapperFixture(t)

	if out, err := runWrapperFixture(t, wrapperBin, fakeTarget, stateFile, "run", "claude", t.TempDir(), "--detach", "--name", "onrise-test-x", "--skills", "off"); err != nil {
		t.Fatalf("run: %v: %s", err, out)
	}
	if names := recordedNames(t, stateFile); len(names) != 1 || names[0] != "onrise-test-x" {
		t.Fatalf("recorded names after run = %v", names)
	}

	// A successful rm must forget the name: ls -q (and sbx.New's sweep)
	// must not keep seeing an already-removed sandbox, and a second rm of
	// the same name must now be rejected rather than forwarded.
	if out, err := runWrapperFixture(t, wrapperBin, fakeTarget, stateFile, "rm", "--force", "onrise-test-x"); err != nil {
		t.Fatalf("rm: %v: %s", err, out)
	}
	if names := recordedNames(t, stateFile); len(names) != 0 {
		t.Fatalf("recorded names after rm = %v, want none", names)
	}
	if out, err := runWrapperFixture(t, wrapperBin, fakeTarget, stateFile, "rm", "--force", "onrise-test-x"); err == nil {
		t.Fatalf("rm of a forgotten name should have been rejected: %s", out)
	}

	// rm, stop and policy accept only their one exact argument shape.
	if out, err := runWrapperFixture(t, wrapperBin, fakeTarget, stateFile, "run", "claude", t.TempDir(), "--detach", "--name", "onrise-test-y", "--skills", "off"); err != nil {
		t.Fatalf("run: %v: %s", err, out)
	}
	if out, err := runWrapperFixture(t, wrapperBin, fakeTarget, stateFile, "rm", "--force", "onrise-test-y", "someone-elses"); err == nil {
		t.Fatalf("rm with an extra argument should have been rejected: %s", out)
	}
	if out, err := runWrapperFixture(t, wrapperBin, fakeTarget, stateFile, "stop", "onrise-test-y", "extra"); err == nil {
		t.Fatalf("stop with an extra argument should have been rejected: %s", out)
	}
	if out, err := runWrapperFixture(t, wrapperBin, fakeTarget, stateFile, "policy", "allow", "network", "api.anthropic.com", "--sandbox", "onrise-test-y", "extra"); err == nil {
		t.Fatalf("policy with an extra argument should have been rejected: %s", out)
	}
	if out, err := runWrapperFixture(t, wrapperBin, fakeTarget, stateFile, "policy", "allow", "network", "api.anthropic.com", "--sandbox", "onrise-test-y"); err != nil {
		t.Fatalf("policy with the exact shape should have been forwarded: %v: %s", err, out)
	}
	if out, err := runWrapperFixture(t, wrapperBin, fakeTarget, stateFile, "rm", "--force", "onrise-test-y"); err != nil {
		t.Fatalf("rm: %v: %s", err, out)
	}
}
