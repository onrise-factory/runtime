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
