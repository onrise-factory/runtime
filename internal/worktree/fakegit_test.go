package worktree

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// buildFakeGit writes an executable shell script named "git" with the
// given body into a fresh t.TempDir() and prepends that directory to
// PATH for the duration of the test (via t.Setenv), so exec.Command("git",
// ...) resolves to the fake instead of the real binary.
func buildFakeGit(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" + body
	path := filepath.Join(dir, "git")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil { //nolint:gosec // test fixture, not a secret
		t.Fatalf("write fake git: %v", err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// fakeGitOldVersion installs a fake git that answers "git --version" with
// an old version string and exits nonzero for any other invocation.
func fakeGitOldVersion(t *testing.T, version string) {
	t.Helper()
	buildFakeGit(t, fmt.Sprintf(`if [ "$1" = "--version" ]; then
  echo "git version %s"
  exit 0
fi
exit 1
`, version))
}

// fakeGitLoggingProxy installs a fake git that appends every
// invocation's argv to logPath, then forwards the call to realGit — the
// genuine git binary — except that it rejects (exits nonzero, without
// forwarding) any "worktree add" invocation after the first logged one.
// This proves a stronger claim than inspecting the resulting directory
// tree: that Create's idempotent path truly runs no second
// `worktree add`.
func fakeGitLoggingProxy(t *testing.T, realGit, logPath string) {
	t.Helper()
	buildFakeGit(t, fmt.Sprintf(`echo "$@" >> %q
is_add=0
prev=""
for arg in "$@"; do
  if [ "$prev" = "worktree" ] && [ "$arg" = "add" ]; then
    is_add=1
  fi
  prev="$arg"
done
if [ "$is_add" = "1" ]; then
  count=$(grep -c "worktree add" %q)
  if [ "$count" -gt 1 ]; then
    exit 1
  fi
fi
exec %q "$@"
`, logPath, logPath, realGit))
}
