package doctor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckGitHub_NeverLeaksToken(t *testing.T) {
	const sentinel = "sekrit-token-value-should-never-appear"
	t.Setenv("GITHUB_TOKEN", sentinel)
	installFakeBinary(t, "gh", "echo "+sentinel+"\nexit 0\n")

	check := checkGitHub(context.Background())

	if strings.Contains(check.Detail, sentinel) {
		t.Errorf("Detail = %q, contains the sentinel token", check.Detail)
	}
	b, err := json.Marshal(check)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if strings.Contains(string(b), sentinel) {
		t.Errorf("json = %q, contains the sentinel token", string(b))
	}
}

// restrictedHome builds a temp HOME holding .claude, .codex and
// .config/gh (with XDG_CONFIG_HOME pointing at .config inside it),
// all at mode 000, and points those env vars at it.
func restrictedHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	for _, dir := range []string{".claude", ".codex", ".config", filepath.Join(".config", "gh")} {
		if err := os.MkdirAll(filepath.Join(home, dir), 0o700); err != nil {
			t.Fatalf("MkdirAll %s: %v", dir, err)
		}
	}
	for _, dir := range []string{".claude", ".codex", filepath.Join(".config", "gh"), ".config"} {
		if err := os.Chmod(filepath.Join(home, dir), 0o000); err != nil {
			t.Fatalf("Chmod %s: %v", dir, err)
		}
	}
	t.Cleanup(func() {
		for _, dir := range []string{".claude", ".codex", filepath.Join(".config", "gh"), ".config"} {
			_ = os.Chmod(filepath.Join(home, dir), 0o700) //nolint:gosec // test cleanup: restores access so t.TempDir() can remove it
		}
	})
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	return home
}

func TestRun_NoCheckOpensCLIConfigDir(t *testing.T) {
	t.Setenv("ONRISE_HOME", t.TempDir())
	t.Setenv("GITHUB_TOKEN", "x")
	installFakeTools(t, "git", "gh", "claude", "codex", "srt", "sbx", "node", "bwrap")

	control := Run(context.Background())

	restrictedHome(t)

	restricted := Run(context.Background())

	if len(control.Checks) != len(restricted.Checks) {
		t.Fatalf("control has %d checks, restricted has %d", len(control.Checks), len(restricted.Checks))
	}
	for i := range control.Checks {
		if control.Checks[i] != restricted.Checks[i] {
			t.Errorf("check %d differs: control = %+v, restricted (unreadable CLI config dirs) = %+v", i, control.Checks[i], restricted.Checks[i])
		}
	}
	if control.Exit != restricted.Exit {
		t.Errorf("Exit differs: control = %d, restricted = %d", control.Exit, restricted.Exit)
	}
}
