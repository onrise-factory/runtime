package host_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/executor/host"
)

func codexInput(dir string) core.StepInput {
	return core.StepInput{WorkDir: dir, Prompt: "do the thing", RunID: "codex", StepID: "step", AttemptID: "attempt"}
}

func readCapture(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // test-owned capture path
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestRun_CodexArgvAndStdin(t *testing.T) {
	for _, prompt := range []string{"do the thing", "another prompt"} {
		t.Run(prompt, func(t *testing.T) {
			root := t.TempDir()
			argv, stdin, cwd := filepath.Join(root, "argv"), filepath.Join(root, "stdin"), filepath.Join(root, "cwd")
			workDir := t.TempDir()
			input := codexInput(workDir)
			input.Prompt = prompt
			e := host.New(newFakeBlobStore(), host.WithCodex(), host.WithCodexPath(fakeCodexBin), host.WithSettingsRoot(root), host.WithEnv(baseEnv(
				"FAKECODEX_ARGV_OUT="+argv, "FAKECODEX_STDIN_OUT="+stdin, "FAKECODEX_CWD_OUT="+cwd,
			)))
			if _, err := e.Run(context.Background(), input); err != nil {
				t.Fatal(err)
			}
			want := strings.Join([]string{"exec", "--json", "--sandbox", "workspace-write", "-C", workDir, "-"}, "\n")
			if got := readCapture(t, argv); got != want {
				t.Errorf("argv = %q, want %q", got, want)
			}
			if got := readCapture(t, stdin); got != prompt {
				t.Errorf("stdin = %q", got)
			}
			if got := readCapture(t, cwd); got != workDir {
				t.Errorf("cwd = %q, want %q", got, workDir)
			}
		})
	}
}
