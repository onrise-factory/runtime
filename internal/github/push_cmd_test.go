package github

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
)

func assertEnvContains(t *testing.T, env []string, want string) {
	t.Helper()
	for _, e := range env {
		if e == want {
			return
		}
	}
	t.Fatalf("cmd.Env does not contain %q (env: %v)", want, env)
}

func TestBuildPushCmd_TokenNeverInArgsEnvCarriesAskpass(t *testing.T) {
	const token = "super-secret-token-xyz" //nolint:gosec // test fixture value, not a real credential

	t.Run("non-onrise branch: no force-with-lease", func(t *testing.T) {
		cmd := buildPushCmd(context.Background(), "/some/dir", "feature/foo", "", token, "/path/to/askpass.sh")

		for _, arg := range cmd.Args {
			if strings.Contains(arg, token) {
				t.Fatalf("cmd.Args contains the token: %v", cmd.Args)
			}
			if strings.HasPrefix(arg, "--force-with-lease") {
				t.Fatalf("cmd.Args contains --force-with-lease for a non-onrise branch: %v", cmd.Args)
			}
		}
		assertEnvContains(t, cmd.Env, "GIT_ASKPASS=/path/to/askpass.sh")
		assertEnvContains(t, cmd.Env, "GIT_TERMINAL_PROMPT=0")
		assertEnvContains(t, cmd.Env, askpassTokenEnv+"="+token)
	})

	t.Run("onrise branch: force-with-lease with expected commit", func(t *testing.T) {
		cmd := buildPushCmd(context.Background(), "/some/dir", "onrise/run-1", "abc123", token, "/path/to/askpass.sh")

		want := "--force-with-lease=refs/heads/onrise/run-1:abc123"
		found := false
		for _, arg := range cmd.Args {
			if arg == want {
				found = true
			}
			if strings.Contains(arg, token) {
				t.Fatalf("cmd.Args contains the token: %v", cmd.Args)
			}
		}
		if !found {
			t.Fatalf("cmd.Args = %v, want to contain %q", cmd.Args, want)
		}
	})
}

func TestBuildPushCmd_DisablesConfiguredCredentialHelpers(t *testing.T) {
	cmd := buildPushCmd(context.Background(), "/some/dir", "feature/foo", "", "tok", "/path/to/askpass.sh")

	// "-c credential.helper=" must appear, and before "push", so a
	// credential.helper configured in the repository's own .git/config (or
	// global/system config) is never consulted or invoked for this push —
	// only GIT_ASKPASS supplies the token.
	wantFlag, wantValue := "-c", "credential.helper="
	flagIdx, pushIdx := -1, -1
	for i, arg := range cmd.Args {
		if arg == wantFlag && i+1 < len(cmd.Args) && cmd.Args[i+1] == wantValue {
			flagIdx = i
		}
		if arg == "push" {
			pushIdx = i
		}
	}
	if flagIdx == -1 {
		t.Fatalf("cmd.Args = %v, want %q followed by %q", cmd.Args, wantFlag, wantValue)
	}
	if pushIdx == -1 || flagIdx > pushIdx {
		t.Fatalf("cmd.Args = %v, want %q %q to precede the push subcommand", cmd.Args, wantFlag, wantValue)
	}
}

func TestAskpassHelper_PrintsTokenFromEnv(t *testing.T) {
	path, cleanup, err := writeAskpassHelper()
	if err != nil {
		t.Fatalf("writeAskpassHelper() unexpected error: %v", err)
	}

	const token = "another-secret-token" //nolint:gosec // test fixture value, not a real credential
	cmd := exec.Command(path, "Username for 'https://github.com': ") //nolint:gosec // path is this test's own writeAskpassHelper() output, not external input
	cmd.Env = append(os.Environ(), askpassTokenEnv+"="+token)

	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		t.Fatalf("askpass helper run failed: %v", err)
	}
	if got := stdout.String(); got != token {
		t.Fatalf("askpass helper stdout = %q, want %q", got, token)
	}

	cleanup()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("askpass helper file still exists after cleanup: err=%v", err)
	}
}
