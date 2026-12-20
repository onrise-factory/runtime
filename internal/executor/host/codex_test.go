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

func TestRun_CodexOutcomeEvents(t *testing.T) {
	for _, tc := range []struct {
		name   string
		lines  []string
		failed bool
	}{
		{"completed", []string{`{"type":"thread.started","thread_id":"thread-7"}`, `{"type":"item.completed","item":{"type":"agent_message","text":"final answer"}}`, `{"type":"turn.completed"}`, `{"type":"future.event"}`}, false},
		{"failed", []string{`{"type":"thread.started","thread_id":"thread-7"}`, `{"type":"turn.failed","error":{"message":"bad"}}`}, true},
		{"missing terminal", []string{`{"type":"thread.started","thread_id":"thread-7"}`}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			blobs := newFakeBlobStore()
			script := writeScript(t, fakeScript{Lines: tc.lines})
			e := host.New(blobs, host.WithCodex(), host.WithCodexPath(fakeCodexBin), host.WithEnv(baseEnv("FAKECODEX_SCRIPT="+script)))
			got, err := e.Run(context.Background(), codexInput(t.TempDir()))
			if err != nil {
				t.Fatal(err)
			}
			wantStatus := core.StepSucceeded
			if tc.failed {
				wantStatus = core.StepFailed
			}
			if got.Status != wantStatus {
				t.Errorf("status = %q, want %q", got.Status, wantStatus)
			}
			if got.CLIVersion != "fakecodex-test-version" {
				t.Errorf("version = %q", got.CLIVersion)
			}
			if tc.name != "missing terminal" {
				if got.SessionID != "thread-7" {
					t.Errorf("session = %q", got.SessionID)
				}
			}
			if tc.name == "completed" && got.FinalText != "final answer" {
				t.Errorf("final text = %q", got.FinalText)
			}
			b, ok := blobs.get("runs/codex/steps/step/attempts/attempt/transcript.jsonl")
			if !ok || string(b) != strings.Join(tc.lines, "\n")+"\n" {
				t.Errorf("transcript = %q", b)
			}
		})
	}
}
