package doctor

import (
	"os"
	"path/filepath"
	"testing"
)

// installFakeBinary writes an executable #!/bin/sh script named name,
// with the given body, into a fresh t.TempDir() and prepends that
// directory to PATH for the duration of the test, so exec.Command(name,
// ...) resolves to the fake instead of any real binary. Mirrors
// internal/worktree/fakegit_test.go's buildFakeGit.
func installFakeBinary(t *testing.T, name, body string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n" + body
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil { //nolint:gosec // test fixture, not a secret
		t.Fatalf("write fake %s: %v", name, err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// emptyPath clears PATH for the duration of the test, so no real
// binary can be found by name.
func emptyPath(t *testing.T) {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
}

// installFakeTools builds a fresh PATH directory containing only the
// named fake binaries, each answering any invocation with exit 0, so
// a dependency not listed is absent. git prints a real version string
// (worktree.CheckGitVersion parses it); the agent CLIs print their own
// version string too, so their OK detail is non-empty.
func installFakeTools(t *testing.T, names ...string) {
	t.Helper()
	dir := t.TempDir()
	for _, name := range names {
		body := "exit 0\n"
		switch name {
		case "git":
			body = "echo 'git version 9.9.9'\nexit 0\n"
		case "claude", "codex", "srt", "sbx":
			body = "echo '" + name + " version 1.0.0'\nexit 0\n"
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil { //nolint:gosec // test fixture, not a secret
			t.Fatalf("write fake %s: %v", name, err)
		}
	}
	t.Setenv("PATH", dir)
}
