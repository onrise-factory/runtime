package host_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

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
			gotCWD, err := filepath.EvalSymlinks(readCapture(t, cwd))
			if err != nil {
				t.Fatalf("resolve captured cwd: %v", err)
			}
			wantCWD, err := filepath.EvalSymlinks(workDir)
			if err != nil {
				t.Fatalf("resolve worktree cwd: %v", err)
			}
			if gotCWD != wantCWD {
				t.Errorf("cwd = %q, want %q", gotCWD, wantCWD)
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

func TestRun_CodexCumulativeTokens(t *testing.T) {
	lines := []string{
		`{"type":"thread.started","thread_id":"t"}`,
		`{"type":"token_count","info":{"total_token_usage":{"input_tokens":2,"cached_input_tokens":1,"output_tokens":3}}}`,
		`{"type":"token_count","info":{"total_token_usage":{"input_tokens":5,"cached_input_tokens":2,"output_tokens":4}}}`,
		`{"type":"token_count","info":{"total_token_usage":{"input_tokens":8,"cached_input_tokens":3,"output_tokens":6}}}`,
		`{"type":"turn.completed"}`,
	}
	blobs := newFakeBlobStore()
	e := host.New(blobs, host.WithCodex(), host.WithCodexPath(fakeCodexBin), host.WithEnv(baseEnv("FAKECODEX_SCRIPT="+writeScript(t, fakeScript{Lines: lines}))))
	got, err := e.Run(context.Background(), codexInput(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != core.StepSucceeded || got.InputTokens != 8 || got.CachedTokens != 3 || got.OutputTokens != 6 {
		t.Errorf("result = %+v, want succeeded and 8/3/6 tokens", got)
	}
	claude := host.New(newFakeBlobStore(), host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+writeScript(t, fakeScript{Lines: []string{
		`{"type":"assistant","message":{"usage":{"input_tokens":2,"output_tokens":3}}}`,
		`{"type":"assistant","message":{"usage":{"input_tokens":4,"output_tokens":5}}}`,
		`{"type":"result","result":"done","usage":{"input_tokens":6,"output_tokens":8}}`,
	}}))))
	claudeResult, err := claude.Run(context.Background(), codexInput(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	if claudeResult.InputTokens != 6 || claudeResult.OutputTokens != 8 {
		t.Errorf("Claude result = %+v", claudeResult)
	}
}

func TestRun_CodexTokenLimitStopsTree(t *testing.T) {
	root := t.TempDir()
	pidPath := filepath.Join(root, "child-pid")
	trigger := `{"type":"token_count","info":{"total_token_usage":{"input_tokens":8,"cached_input_tokens":3,"output_tokens":6}}}`
	lines := []string{`{"type":"token_count","info":{"total_token_usage":{"input_tokens":2,"cached_input_tokens":1,"output_tokens":3}}}`, trigger}
	blobs := newFakeBlobStore()
	e := host.New(blobs, host.WithCodex(), host.WithCodexPath(fakeCodexBin), host.WithMaxTokensPerStep(10), host.WithGrace(100*time.Millisecond), host.WithEnv(baseEnv(
		"FAKECODEX_SCRIPT="+writeScript(t, fakeScript{Lines: lines}), "FAKECODEX_SLEEP=5s", "FAKECODEX_SPAWN_CHILD=1", "FAKECODEX_CHILD_PID_OUT="+pidPath,
	)))
	start := time.Now()
	got, err := e.Run(context.Background(), codexInput(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 2100*time.Millisecond {
		t.Errorf("stop took %s", time.Since(start))
	}
	if got.Status != core.StepTokenLimit || got.InputTokens != 8 || got.CachedTokens != 3 || got.OutputTokens != 6 {
		t.Errorf("result = %+v", got)
	}
	pid, err := strconv.Atoi(readCapture(t, pidPath))
	if err != nil {
		t.Fatal(err)
	}
	if processRunning(pid) {
		t.Errorf("child %d still running", pid)
	}
	b, _ := blobs.get("runs/codex/steps/step/attempts/attempt/transcript.jsonl")
	if !strings.Contains(string(b), trigger+"\n") {
		t.Errorf("trigger not persisted: %q", b)
	}
}

func processRunning(pid int) bool {
	b, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat")) //nolint:gosec // test inspects its own child
	if os.IsNotExist(err) {
		return false
	}
	if err != nil {
		return true
	}
	parts := strings.SplitN(string(b), ") ", 2)
	return len(parts) != 2 || !strings.HasPrefix(parts[1], "Z ")
}

func TestRun_CodexIdleDeadlineResetsPerLine(t *testing.T) {
	lines := []string{`{"type":"future.event","n":1}`, `{"type":"future.event","n":2}`, `{"type":"future.event","n":3}`, `{"type":"turn.completed"}`}
	e := host.New(newFakeBlobStore(), host.WithCodex(), host.WithCodexPath(fakeCodexBin), host.WithIdleTimeout(120*time.Millisecond), host.WithEnv(baseEnv(
		"FAKECODEX_SCRIPT="+writeScript(t, fakeScript{Lines: lines}), "FAKECODEX_LINE_DELAYS=60ms,60ms,60ms,60ms",
	)))
	start := time.Now()
	got, err := e.Run(context.Background(), codexInput(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != core.StepSucceeded || time.Since(start) < 200*time.Millisecond {
		t.Errorf("result = %+v after %s", got, time.Since(start))
	}

	silent := host.New(newFakeBlobStore(), host.WithCodex(), host.WithCodexPath(fakeCodexBin), host.WithIdleTimeout(100*time.Millisecond), host.WithGrace(50*time.Millisecond), host.WithEnv(baseEnv(
		"FAKECODEX_SCRIPT="+writeScript(t, fakeScript{Lines: []string{`{"type":"future.event"}`}}), "FAKECODEX_SLEEP=5s",
	)))
	start = time.Now()
	got, err = silent.Run(context.Background(), codexInput(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != core.StepIdleTimeout || time.Since(start) > 2100*time.Millisecond {
		t.Errorf("silent result = %+v after %s", got, time.Since(start))
	}
}

func TestRun_CodexEnvironmentAndMissingBinary(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, ".codex")
	if err := os.Mkdir(config, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(config, 0o700) }) //nolint:gosec // test directory needs execute permission for cleanup
	envOut := filepath.Join(t.TempDir(), "env")
	e := host.New(newFakeBlobStore(), host.WithCodex(), host.WithCodexPath(fakeCodexBin), host.WithEnv(baseEnv(
		"HOME="+root, "CODEX_HOME=/chosen/codex-home", "GITHUB_TOKEN=secret1", "GH_TOKEN=secret2", "FAKECODEX_ENV_OUT="+envOut,
	)))
	if _, err := e.Run(context.Background(), codexInput(t.TempDir())); err != nil {
		t.Fatal(err)
	}
	env := "\n" + readCapture(t, envOut) + "\n"
	if !strings.Contains(env, "\nCODEX_HOME=/chosen/codex-home\n") {
		t.Error("CODEX_HOME changed or absent")
	}
	if strings.Contains(env, "\nGITHUB_TOKEN=") || strings.Contains(env, "\nGH_TOKEN=") {
		t.Errorf("GitHub tokens leaked: %q", env)
	}

	missing := host.New(newFakeBlobStore(), host.WithCodex(), host.WithEnv(baseEnv("PATH=")))
	_, err := missing.Run(context.Background(), codexInput(t.TempDir()))
	if !errors.Is(err, host.ErrCodexNotFound) || !strings.Contains(err.Error(), "codex") || !strings.HasSuffix(err.Error(), "run `onrise doctor`") {
		t.Errorf("missing codex error = %v", err)
	}
	claude := host.New(newFakeBlobStore(), host.WithEnv(baseEnv("PATH=")))
	_, err = claude.Run(context.Background(), codexInput(t.TempDir()))
	if !errors.Is(err, host.ErrClaudeNotFound) {
		t.Errorf("missing claude error = %v", err)
	}
}

func TestRun_CodexBlobLayout(t *testing.T) {
	for _, tc := range []struct {
		name    string
		lines   []string
		options []host.Option
		envKey  string
	}{
		{"codex", []string{`{"type":"thread.started","thread_id":"t"}`, `{"type":"turn.completed"}`}, []host.Option{host.WithCodex(), host.WithCodexPath(fakeCodexBin)}, "FAKECODEX_SCRIPT="},
		{"claude", []string{`{"type":"system"}`, `{"type":"result","result":"done"}`}, []host.Option{host.WithClaudePath(fakeClaudeBin)}, "FAKECLAUDE_SCRIPT="},
	} {
		t.Run(tc.name, func(t *testing.T) {
			blobs := newFakeBlobStore()
			script := writeScript(t, fakeScript{Lines: tc.lines, Stderr: []string{"diagnostic"}})
			opts := append(tc.options, host.WithEnv(baseEnv(tc.envKey+script)))
			e := host.New(blobs, opts...)
			got, err := e.Run(context.Background(), codexInput(t.TempDir()))
			if err != nil || got.Status != core.StepSucceeded {
				t.Fatalf("result = %+v, err = %v", got, err)
			}
			prefix := "runs/codex/steps/step/attempts/attempt/"
			transcript, ok := blobs.get(prefix + "transcript.jsonl")
			if !ok || string(transcript) != strings.Join(tc.lines, "\n")+"\n" {
				t.Errorf("transcript = %q", transcript)
			}
			stderr, ok := blobs.get(prefix + "stderr-tail.txt")
			if !ok || string(stderr) != "diagnostic" {
				t.Errorf("stderr tail = %q, present = %t", stderr, ok)
			}
		})
	}
}
