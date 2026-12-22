package isolation

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onrise-factory/runtime/internal/executor/sbx"
)

// shQuote single-quotes s for embedding literally into a POSIX shell
// script, escaping any single quote it contains.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// buildSbxWrapper returns a POSIX shell script that stands in for the
// real sbx binary on PATH, for the real sbx.Executor to drive
// unmodified. Every command but these two passes through to realSbx
// unchanged:
//   - "exec <name> ... claude ..." (starting the agent) becomes
//     "exec <name> <everything between the name and the exact "claude"
//     token> sh <probePath>": the probe never reads CLI args, but a
//     prefix such as "env -u GH_TOKEN -u GITHUB_TOKEN" between the name
//     and "claude" survives into the substituted call. The scan starts
//     only after the sandbox name, so a sandbox named "claude" never
//     matches on its own name. A subshell does the scan so a caller
//     whose command has no "claude" token falls through to the plain
//     passthrough below with "$@" untouched.
//   - "ls -q" (sbx.New's startup sweep, which deletes every "onrise-*"
//     name it can see) is filtered to names starting with ownPrefix.
//     realSbx's own output is captured first, so a failing real ls
//     exits with its real status and stderr instead of looking like an
//     empty, successful list: piping straight into the filter would
//     report the filter's own exit status (0) regardless.
func buildSbxWrapper(realSbx, probePath, ownPrefix string) string {
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	b.WriteString("real=" + shQuote(realSbx) + "\n")
	b.WriteString("probe=" + shQuote(probePath) + "\n")
	b.WriteString("prefix=" + shQuote(ownPrefix) + "\n")
	b.WriteString(`if [ "$1" = "exec" ]; then` + "\n")
	b.WriteString("\tname=\"$2\"\n")
	b.WriteString("\tcmdprefix=$(\n")
	b.WriteString("\t\tshift 2\n")
	b.WriteString("\t\tout=\"\"\n")
	b.WriteString("\t\twhile [ $# -gt 0 ]; do\n")
	b.WriteString("\t\t\tif [ \"$1\" = \"claude\" ]; then\n")
	b.WriteString("\t\t\t\tprintf '%s' \"$out\"\n")
	b.WriteString("\t\t\t\texit 0\n")
	b.WriteString("\t\t\tfi\n")
	b.WriteString("\t\t\tout=\"$out $1\"\n")
	b.WriteString("\t\t\tshift\n")
	b.WriteString("\t\tdone\n")
	b.WriteString("\t\texit 1\n")
	b.WriteString("\t)\n")
	b.WriteString("\tfound=$?\n")
	b.WriteString("\tif [ \"$found\" -eq 0 ]; then\n")
	b.WriteString("\t\texec \"$real\" exec \"$name\" $cmdprefix sh \"$probe\"\n")
	b.WriteString("\tfi\n")
	b.WriteString("fi\n")
	b.WriteString(`if [ "$1" = "ls" ] && [ "$2" = "-q" ] && [ $# -eq 2 ]; then` + "\n")
	b.WriteString("\tout=$(\"$real\" ls -q)\n")
	b.WriteString("\tstatus=$?\n")
	b.WriteString("\tif [ $status -ne 0 ]; then\n")
	b.WriteString("\t\texit $status\n")
	b.WriteString("\tfi\n")
	b.WriteString("\tprintf '%s\\n' \"$out\" | while IFS= read -r name; do\n")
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

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path) //nolint:gosec // path is this test's own disposable fixture file
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// fakeSbxScript stands in for sbx: "ls" reports a fixed mix of this
// run's own sandbox and a foreign one; anything else echoes its argv,
// prefixed "argv:". FAKE_SBX_LOG, if set, also appends every argv there.
const fakeSbxScript = `#!/bin/sh
if [ -n "$FAKE_SBX_LOG" ]; then
	printf '%s\n' "$*" >> "$FAKE_SBX_LOG"
fi
if [ "$1" = "ls" ]; then
	printf 'onrise-isolation-l2-abc1\nonrise-other-run-xyz9\n'
	exit 0
fi
printf 'argv:%s\n' "$*"
`

func TestBuildSbxWrapper(t *testing.T) {
	dir := t.TempDir()
	fakeSbx := writeScript(t, dir, "fake-sbx", fakeSbxScript)
	probePath := filepath.Join(dir, "probe.sh")
	wrapper := writeScript(t, dir, "sbx", buildSbxWrapper(fakeSbx, probePath, "onrise-isolation-l2-"))

	cases := []struct {
		name string
		args []string
		want string
	}{
		{
			"rewrites exec claude to the probe, keeping the env prefix",
			[]string{"exec", "onrise-isolation-l2-abc1", "env", "-u", "GH_TOKEN", "-u", "GITHUB_TOKEN", "claude", "-p", "--output-format", "stream-json", "--verbose", "hello"},
			"argv:exec onrise-isolation-l2-abc1 env -u GH_TOKEN -u GITHUB_TOKEN sh " + probePath,
		},
		{"filters foreign sandboxes from ls -q", []string{"ls", "-q"}, "onrise-isolation-l2-abc1"},
		{"passes rm through unchanged", []string{"rm", "--force", "onrise-isolation-l2-abc1"}, "argv:rm --force onrise-isolation-l2-abc1"},
		{
			"passes policy through unchanged",
			[]string{"policy", "allow", "network", "example.com", "--sandbox", "onrise-isolation-l2-abc1"},
			"argv:policy allow network example.com --sandbox onrise-isolation-l2-abc1",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := exec.Command(wrapper, tc.args...).CombinedOutput() //nolint:gosec // disposable test-owned script
			if err != nil {
				t.Fatalf("wrapper: %v: %s", err, out)
			}
			if got := strings.TrimSpace(string(out)); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// fakeSbxFailingLsScript fails any "ls" with a real error, to prove the
// wrapper never turns a genuine failure into an empty, successful list.
const fakeSbxFailingLsScript = `#!/bin/sh
if [ "$1" = "ls" ]; then
	printf 'sbx: daemon unreachable\n' >&2
	exit 1
fi
printf 'argv:%s\n' "$*"
`

func TestBuildSbxWrapper_PropagatesLsFailure(t *testing.T) {
	dir := t.TempDir()
	fakeSbx := writeScript(t, dir, "fake-sbx", fakeSbxFailingLsScript)
	wrapperDir := t.TempDir()
	writeScript(t, wrapperDir, "sbx", buildSbxWrapper(fakeSbx, "/unused/probe.sh", "onrise-isolation-l2-"))

	origPath := os.Getenv("PATH")
	t.Setenv("PATH", wrapperDir+string(os.PathListSeparator)+origPath)
	if _, err := sbx.New(newMemBlobStore(), nil, nil); err == nil {
		t.Fatal("sbx.New: want an error when the wrapped sbx's ls fails, got nil")
	}
}
