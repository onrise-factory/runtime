package isolation

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// shQuote single-quotes s for embedding literally into a POSIX shell
// script, escaping any single quote it contains.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// buildSbxWrapper returns the source of a POSIX shell script that stands
// in for the real sbx binary on PATH, for the real, unmodified
// sbx.Executor to drive. It never bypasses the real sandbox: every
// command other than the two cases below passes straight through to
// realSbx unchanged.
//
//   - argv "exec <name> claude ..." (sbx.Executor's own shape for
//     starting the agent) is rewritten to "exec <name> sh <probePath>",
//     dropping the rest of argv: the probe never reads CLI args.
//   - argv "ls -q" (sbx.New's own shape for its startup sweep) is piped
//     through a filter that keeps only names starting with ownPrefix, so
//     that sweep — which deletes every "onrise-*" name it can see — only
//     ever sees and removes sandboxes this specific test run created.
func buildSbxWrapper(realSbx, probePath, ownPrefix string) string {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("real=" + shQuote(realSbx) + "\n")
	b.WriteString("probe=" + shQuote(probePath) + "\n")
	b.WriteString("prefix=" + shQuote(ownPrefix) + "\n")
	b.WriteString(`if [ "$1" = "exec" ] && [ "$3" = "claude" ]; then` + "\n")
	b.WriteString("\tname=\"$2\"\n")
	b.WriteString("\texec \"$real\" exec \"$name\" sh \"$probe\"\n")
	b.WriteString("fi\n")
	b.WriteString(`if [ "$1" = "ls" ] && [ "$2" = "-q" ] && [ $# -eq 2 ]; then` + "\n")
	b.WriteString("\t\"$real\" ls -q | while IFS= read -r name; do\n")
	b.WriteString("\t\tcase \"$name\" in\n")
	b.WriteString("\t\t\"$prefix\"*) printf '%s\\n' \"$name\" ;;\n")
	b.WriteString("\t\tesac\n")
	b.WriteString("\tdone\n")
	b.WriteString("\texit 0\n")
	b.WriteString("fi\n")
	b.WriteString("exec \"$real\" \"$@\"\n")
	return b.String()
}

// writeScript writes content to dir/name, chmod 0700, and returns its path.
func writeScript(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o700); err != nil { //nolint:gosec // test-owned disposable executable
		t.Fatal(err)
	}
	return path
}

// fakeSbxScript is a stand-in for the real sbx binary: for "ls" it
// prints a fixed mix of this run's own sandboxes and a foreign one; for
// anything else it echoes its own argv, space-joined, prefixed "argv:",
// so a test can assert exactly what the wrapper forwarded.
const fakeSbxScript = `#!/bin/sh
if [ "$1" = "ls" ]; then
	printf 'onrise-isolation-l2-abc1\nonrise-other-run-xyz9\n'
	exit 0
fi
printf 'argv:%s\n' "$*"
`

func TestBuildSbxWrapper_RewritesExecClaudeToProbe(t *testing.T) {
	dir := t.TempDir()
	fakeSbx := writeScript(t, dir, "fake-sbx", fakeSbxScript)
	probePath := filepath.Join(dir, "probe.sh")
	wrapper := writeScript(t, dir, "sbx", buildSbxWrapper(fakeSbx, probePath, "onrise-isolation-l2-"))

	out, err := exec.Command(wrapper, "exec", "onrise-isolation-l2-abc1", "claude", "-p", "--output-format", "stream-json", "--verbose", "hello").CombinedOutput() //nolint:gosec // disposable test-owned script
	if err != nil {
		t.Fatalf("wrapper exec: %v: %s", err, out)
	}
	want := "argv:exec onrise-isolation-l2-abc1 sh " + probePath + "\n"
	if string(out) != want {
		t.Fatalf("got %q, want %q", out, want)
	}
}

func TestBuildSbxWrapper_FiltersForeignSandboxesFromLs(t *testing.T) {
	dir := t.TempDir()
	fakeSbx := writeScript(t, dir, "fake-sbx", fakeSbxScript)
	wrapper := writeScript(t, dir, "sbx", buildSbxWrapper(fakeSbx, "/unused/probe.sh", "onrise-isolation-l2-"))

	out, err := exec.Command(wrapper, "ls", "-q").CombinedOutput() //nolint:gosec // disposable test-owned script
	if err != nil {
		t.Fatalf("wrapper ls -q: %v: %s", err, out)
	}
	got := strings.TrimSpace(string(out))
	if got != "onrise-isolation-l2-abc1" {
		t.Fatalf("got %q, want only this run's own sandbox name", got)
	}
}

func TestBuildSbxWrapper_PassesOtherCommandsThrough(t *testing.T) {
	dir := t.TempDir()
	fakeSbx := writeScript(t, dir, "fake-sbx", fakeSbxScript)
	wrapper := writeScript(t, dir, "sbx", buildSbxWrapper(fakeSbx, "/unused/probe.sh", "onrise-isolation-l2-"))

	out, err := exec.Command(wrapper, "rm", "--force", "onrise-isolation-l2-abc1").CombinedOutput() //nolint:gosec // disposable test-owned script
	if err != nil {
		t.Fatalf("wrapper rm: %v: %s", err, out)
	}
	want := "argv:rm --force onrise-isolation-l2-abc1\n"
	if string(out) != want {
		t.Fatalf("got %q, want %q", out, want)
	}

	out, err = exec.Command(wrapper, "policy", "allow", "network", "example.com", "--sandbox", "onrise-isolation-l2-abc1").CombinedOutput() //nolint:gosec // disposable test-owned script
	if err != nil {
		t.Fatalf("wrapper policy: %v: %s", err, out)
	}
	want = "argv:policy allow network example.com --sandbox onrise-isolation-l2-abc1\n"
	if string(out) != want {
		t.Fatalf("got %q, want %q", out, want)
	}
}
