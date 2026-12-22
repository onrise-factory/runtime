package sbx

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// buildWrapperFixture builds the real-sbx test wrapper and a fake target for
// it to forward to, so its fail-closed logic can be exercised without
// touching the real sbx. The fake target logs every call it receives to
// logFile, and its "ls -q" answers FAKE_TARGET_EXISTING_NAME (if set) or
// fails outright when FAKE_TARGET_LIST_FAIL=1; every other call succeeds
// with no output.
func buildWrapperFixture(t *testing.T) (wrapperBin, fakeTarget, stateFile, logFile string) {
	t.Helper()
	dir := t.TempDir()
	wrapperBin = filepath.Join(dir, "wrapper")
	out, err := exec.Command("go", "build", "-o", wrapperBin, "./testdata/realagentwrapper").CombinedOutput() //nolint:gosec // fixed test fixture build
	if err != nil {
		t.Fatalf("build wrapper: %v: %s", err, out)
	}
	fakeTarget = filepath.Join(dir, "faketarget")
	fakeTargetScript := `#!/bin/sh
if [ -n "${FAKE_TARGET_LOG:-}" ]; then
  echo "$@" >> "$FAKE_TARGET_LOG"
fi
if [ "$1" = "ls" ] && [ "$2" = "-q" ]; then
  if [ "${FAKE_TARGET_LIST_FAIL:-}" = "1" ]; then
    exit 1
  fi
  if [ -n "${FAKE_TARGET_EXISTING_NAME:-}" ]; then
    printf '%s\n' "$FAKE_TARGET_EXISTING_NAME"
  fi
fi
exit 0
`
	if err := os.WriteFile(fakeTarget, []byte(fakeTargetScript), 0o700); err != nil { //nolint:gosec // test fixture under t.TempDir()
		t.Fatal(err)
	}
	stateFile = filepath.Join(dir, "state.json")
	if err := os.WriteFile(stateFile, []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	logFile = filepath.Join(dir, "faketarget-calls.log")
	return wrapperBin, fakeTarget, stateFile, logFile
}

func runWrapperFixture(t *testing.T, wrapperBin, fakeTarget, stateFile, logFile string, args ...string) ([]byte, error) {
	t.Helper()
	return runWrapperFixtureWithEnv(t, wrapperBin, fakeTarget, stateFile, logFile, nil, args...)
}

func runWrapperFixtureWithEnv(t *testing.T, wrapperBin, fakeTarget, stateFile, logFile string, extraEnv []string, args ...string) ([]byte, error) {
	t.Helper()
	cmd := exec.Command(wrapperBin, args...) //nolint:gosec // fixed test binary, fixed argv
	cmd.Env = append(os.Environ(), "REALSBX_PATH="+fakeTarget, "REALSBX_STATE="+stateFile, "FAKE_TARGET_LOG="+logFile)
	cmd.Env = append(cmd.Env, extraEnv...)
	return cmd.CombinedOutput()
}

func logContains(t *testing.T, logFile, substr string) bool {
	t.Helper()
	data, err := os.ReadFile(logFile) //nolint:gosec // test-owned log file under t.TempDir()
	if os.IsNotExist(err) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Contains(string(data), substr)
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
	wrapperBin, fakeTarget, stateFile, logFile := buildWrapperFixture(t)

	if out, err := runWrapperFixture(t, wrapperBin, fakeTarget, stateFile, logFile, "run", "claude", t.TempDir(), "--detach", "--name", "onrise-test-x", "--skills", "off"); err != nil {
		t.Fatalf("run: %v: %s", err, out)
	}
	if names := recordedNames(t, stateFile); len(names) != 1 || names[0] != "onrise-test-x" {
		t.Fatalf("recorded names after run = %v", names)
	}

	// A second run with the name this test has already recorded must be
	// refused and not forwarded, even though the fake target's own list
	// is empty.
	if out, err := runWrapperFixture(t, wrapperBin, fakeTarget, stateFile, logFile, "run", "claude", t.TempDir(), "--detach", "--name", "onrise-test-x", "--skills", "off"); err == nil {
		t.Fatalf("run with an already-recorded name should have been rejected: %s", out)
	}
	if names := recordedNames(t, stateFile); len(names) != 1 || names[0] != "onrise-test-x" {
		t.Fatalf("recorded names after refused run = %v, want unchanged", names)
	}
	if runCallCount(t, logFile) != 1 {
		t.Fatalf("a refused run must not be forwarded: log = %q", mustReadLog(t, logFile))
	}

	// A successful rm must forget the name: ls -q (and sbx.New's sweep)
	// must not keep seeing an already-removed sandbox, and a second rm of
	// the same name must now be rejected rather than forwarded.
	if out, err := runWrapperFixture(t, wrapperBin, fakeTarget, stateFile, logFile, "rm", "--force", "onrise-test-x"); err != nil {
		t.Fatalf("rm: %v: %s", err, out)
	}
	if names := recordedNames(t, stateFile); len(names) != 0 {
		t.Fatalf("recorded names after rm = %v, want none", names)
	}
	if out, err := runWrapperFixture(t, wrapperBin, fakeTarget, stateFile, logFile, "rm", "--force", "onrise-test-x"); err == nil {
		t.Fatalf("rm of a forgotten name should have been rejected: %s", out)
	}

	// rm, stop and policy accept only their one exact argument shape.
	if out, err := runWrapperFixture(t, wrapperBin, fakeTarget, stateFile, logFile, "run", "claude", t.TempDir(), "--detach", "--name", "onrise-test-y", "--skills", "off"); err != nil {
		t.Fatalf("run: %v: %s", err, out)
	}
	if out, err := runWrapperFixture(t, wrapperBin, fakeTarget, stateFile, logFile, "rm", "--force", "onrise-test-y", "someone-elses"); err == nil {
		t.Fatalf("rm with an extra argument should have been rejected: %s", out)
	}
	if out, err := runWrapperFixture(t, wrapperBin, fakeTarget, stateFile, logFile, "stop", "onrise-test-y", "extra"); err == nil {
		t.Fatalf("stop with an extra argument should have been rejected: %s", out)
	}
	if out, err := runWrapperFixture(t, wrapperBin, fakeTarget, stateFile, logFile, "policy", "allow", "network", "api.anthropic.com", "--sandbox", "onrise-test-y", "extra"); err == nil {
		t.Fatalf("policy with an extra argument should have been rejected: %s", out)
	}
	if out, err := runWrapperFixture(t, wrapperBin, fakeTarget, stateFile, logFile, "policy", "allow", "network", "api.anthropic.com", "--sandbox", "onrise-test-y"); err != nil {
		t.Fatalf("policy with the exact shape should have been forwarded: %v: %s", err, out)
	}
	if out, err := runWrapperFixture(t, wrapperBin, fakeTarget, stateFile, logFile, "rm", "--force", "onrise-test-y"); err != nil {
		t.Fatalf("rm: %v: %s", err, out)
	}
}

// TestRealAgentWrapperRefusesToClaimAnExistingName exercises run's
// pre-check against the real sbx's own "ls -q", against a fake target,
// never the real sbx.
func TestRealAgentWrapperRefusesToClaimAnExistingName(t *testing.T) {
	wrapperBin, fakeTarget, stateFile, logFile := buildWrapperFixture(t)

	// A name the fake target's "ls -q" reports as already existing must be
	// refused, and the run call must never reach the fake target at all.
	existingEnv := []string{"FAKE_TARGET_EXISTING_NAME=onrise-test-existing"}
	out, err := runWrapperFixtureWithEnv(t, wrapperBin, fakeTarget, stateFile, logFile, existingEnv, "run", "claude", t.TempDir(), "--detach", "--name", "onrise-test-existing", "--skills", "off")
	if err == nil {
		t.Fatalf("run with an already-existing name should have been rejected: %s", out)
	}
	if len(recordedNames(t, stateFile)) != 0 {
		t.Fatal("an already-existing name must not be recorded")
	}
	if logContains(t, logFile, "run claude") {
		t.Fatalf("a refused run must not be forwarded: log = %q", mustReadLog(t, logFile))
	}

	// A following rm --force of that name must also be refused: the
	// wrapper never recorded it, so it is not this test's to remove.
	out, err = runWrapperFixtureWithEnv(t, wrapperBin, fakeTarget, stateFile, logFile, existingEnv, "rm", "--force", "onrise-test-existing")
	if err == nil {
		t.Fatalf("rm of a name this test never created should have been rejected: %s", out)
	}
	if logContains(t, logFile, "rm --force onrise-test-existing") {
		t.Fatalf("a refused rm must not be forwarded: log = %q", mustReadLog(t, logFile))
	}

	// A failing "ls -q" on the real sbx must also refuse the run: the
	// wrapper cannot otherwise confirm the name is not already in use.
	listFailEnv := []string{"FAKE_TARGET_LIST_FAIL=1"}
	out, err = runWrapperFixtureWithEnv(t, wrapperBin, fakeTarget, stateFile, logFile, listFailEnv, "run", "claude", t.TempDir(), "--detach", "--name", "onrise-test-unconfirmed", "--skills", "off")
	if err == nil {
		t.Fatalf("run should have been rejected when the existing-name check fails: %s", out)
	}
	if len(recordedNames(t, stateFile)) != 0 {
		t.Fatal("a name must not be recorded when the existing-name check fails")
	}
	if logContains(t, logFile, "run claude") {
		t.Fatalf("a refused run must not be forwarded: log = %q", mustReadLog(t, logFile))
	}
}

// TestRealAgentWrapperKeepsFlagsAndEnvPrefixWhenSubstitutingProbe proves
// the wrapper's exec substitution keeps every flag before the sandbox
// name and every token between the name and the agent binary (the
// "env -u GH_TOKEN -u GITHUB_TOKEN" prefix that drops both GitHub
// variables), instead of collapsing the whole call to "exec <name> sh -c
// <probe>" the way it did before the name could be preceded by a flag.
func TestRealAgentWrapperKeepsFlagsAndEnvPrefixWhenSubstitutingProbe(t *testing.T) {
	wrapperBin, fakeTarget, stateFile, logFile := buildWrapperFixture(t)

	name := "onrise-test-probe"
	if out, err := runWrapperFixture(t, wrapperBin, fakeTarget, stateFile, logFile, "run", "claude", t.TempDir(), "--detach", "--name", name, "--skills", "off"); err != nil {
		t.Fatalf("run: %v: %s", err, out)
	}

	probeEnv := []string{"REALSBX_PROBE_SCRIPT=probe-body"}
	out, err := runWrapperFixtureWithEnv(t, wrapperBin, fakeTarget, stateFile, logFile, probeEnv,
		"exec", "-e", "CODEX_HOME=/guest/codex", name, "env", "-u", "GH_TOKEN", "-u", "GITHUB_TOKEN", "codex", "exec", "--json", "-C", "/work")
	if err != nil {
		t.Fatalf("exec: %v: %s", err, out)
	}
	want := "exec -e CODEX_HOME=/guest/codex " + name + " env -u GH_TOKEN -u GITHUB_TOKEN sh -c probe-body"
	if !logContains(t, logFile, want) {
		t.Fatalf("fake target log = %q, want to contain %q", mustReadLog(t, logFile), want)
	}
	if logContains(t, logFile, "exec "+name+" sh -c probe-body") {
		t.Fatal("wrapper collapsed the whole call, dropping flags and the env prefix")
	}
}

// TestRealAgentWrapperForwardsSecretListingOnly proves the wrapper
// forwards only the two read-only secret listing shapes the production
// code uses, scoped to a sandbox this test created, and refuses every
// other secret subcommand without forwarding it.
func TestRealAgentWrapperForwardsSecretListingOnly(t *testing.T) {
	wrapperBin, fakeTarget, stateFile, logFile := buildWrapperFixture(t)

	name := "onrise-test-secret"
	if out, err := runWrapperFixture(t, wrapperBin, fakeTarget, stateFile, logFile, "run", "claude", t.TempDir(), "--detach", "--name", name, "--skills", "off"); err != nil {
		t.Fatalf("run: %v: %s", err, out)
	}

	if out, err := runWrapperFixture(t, wrapperBin, fakeTarget, stateFile, logFile, "secret", "ls", "--sandbox", name, "--json"); err != nil {
		t.Fatalf("secret ls --sandbox: %v: %s", err, out)
	}
	if !logContains(t, logFile, "secret ls --sandbox "+name+" --json") {
		t.Fatalf("sandbox-scoped secret ls was not forwarded: log = %q", mustReadLog(t, logFile))
	}

	if out, err := runWrapperFixture(t, wrapperBin, fakeTarget, stateFile, logFile, "secret", "ls", "--global", "--json"); err != nil {
		t.Fatalf("secret ls --global: %v: %s", err, out)
	}
	if !logContains(t, logFile, "secret ls --global --json") {
		t.Fatalf("global secret ls was not forwarded: log = %q", mustReadLog(t, logFile))
	}

	if out, err := runWrapperFixture(t, wrapperBin, fakeTarget, stateFile, logFile, "secret", "set-custom", "github", "--sandbox", name); err == nil {
		t.Fatalf("secret set-custom should have been rejected: %s", out)
	}
	if logContains(t, logFile, "set-custom") {
		t.Fatal("a refused secret subcommand must not be forwarded")
	}

	if out, err := runWrapperFixture(t, wrapperBin, fakeTarget, stateFile, logFile, "secret", "ls", "--sandbox", "someone-elses", "--json"); err == nil {
		t.Fatalf("secret ls for a sandbox this test did not create should have been rejected: %s", out)
	}
	if logContains(t, logFile, "someone-elses") {
		t.Fatal("a refused secret ls must not be forwarded")
	}
}

func runCallCount(t *testing.T, logFile string) int {
	t.Helper()
	return strings.Count(mustReadLog(t, logFile), "run claude")
}

func mustReadLog(t *testing.T, logFile string) string {
	t.Helper()
	data, err := os.ReadFile(logFile) //nolint:gosec // test-owned log file under t.TempDir()
	if err != nil {
		return ""
	}
	return string(data)
}
