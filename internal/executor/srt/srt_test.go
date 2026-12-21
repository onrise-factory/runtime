package srt

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/executor/host"
	"github.com/onrise-factory/runtime/internal/ownership"
)

type blobs struct{}

func (blobs) Put(_ context.Context, _ string, r io.Reader) error {
	_, err := io.Copy(io.Discard, r)
	return err
}
func (blobs) Get(context.Context, string) (io.ReadCloser, error) { return nil, core.ErrNotFound }
func (blobs) Exists(context.Context, string) (bool, error)       { return false, nil }

func runFixture(t *testing.T, envExtra ...string) (string, string, string, string) {
	return runFixtureWithOptions(t, nil, envExtra...)
}

func runFixtureWithOptions(t *testing.T, extra []host.Option, envExtra ...string) (string, string, string, string) {
	t.Helper()
	home := t.TempDir()
	var err error
	home, err = filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(home, "worktrees", "one")
	if err := os.MkdirAll(work, 0700); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	srtBin := filepath.Join(bin, "srt")
	build := exec.Command("go", "build", "-o", srtBin, "./testdata/fakesrt") //nolint:gosec // fixed test binary build
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build fake: %v %s", err, out)
	}
	for _, name := range []string{"node", "bwrap", "socat", "rg"} {
		body := "#!/bin/sh\nexit 0\n"
		if name == "node" {
			body = "#!/bin/sh\necho v22.12.0\n"
		}
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0700); err != nil { //nolint:gosec // test executable
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	claude := filepath.Join(bin, "claude")
	script := "#!/bin/sh\nif [ \"$1\" = --version ]; then echo v1; exit 0; fi\n/usr/bin/env > \"$FAKECLAUDE_ENV_OUT\"\necho '{\"type\":\"result\",\"result\":\"done\"}'\n"
	if err := os.WriteFile(claude, []byte(script), 0700); err != nil { //nolint:gosec // test executable
		t.Fatal(err)
	}
	argvOut := filepath.Join(home, "argv.json")
	envOut := filepath.Join(home, "env.txt")
	env := append(os.Environ(), "FAKESRT_ARGV_OUT="+argvOut, "FAKECLAUDE_ENV_OUT="+envOut)
	env = append(env, envExtra...)
	options := append([]host.Option{host.WithClaudePath(claude), host.WithEnv(env)}, extra...)
	e, err := New(blobs{}, home, []string{"api.anthropic.com"}, options...)
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.Run(context.Background(), core.StepInput{RunID: "one", StepID: "step", AttemptID: "attempt", WorkDir: work, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	return home, claude, argvOut, envOut
}

func TestRun_FencedPreservesSRTCommand(t *testing.T) {
	probeBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// The fixture's home is allocated inside runFixtureWithOptions, so the
	// trusted attempt directory is independent of the SRT settings path.
	dir := filepath.Join(t.TempDir(), "attempt")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	option := host.WithFencedLaunch(dir, ownership.Record{Attempt: "attempt", Generation: 1, Nonce: "n"}, func() *exec.Cmd { return exec.Command(probeBinary, "-test.run=^TestFencedSRTProbeChild$") }) //nolint:gosec // re-executes this test binary
	home, claude, argvOut, envOut := runFixtureWithOptions(t, []host.Option{option}, "GITHUB_TOKEN=secret", "GH_TOKEN=secret")
	data, err := os.ReadFile(argvOut) //nolint:gosec // test-owned output path
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	want := []string{"--settings", filepath.Join(home, "runs", "one", "srt-settings.json"), "--", claude, "-p", "--output-format", "stream-json", "--verbose", "--settings", filepath.Join(home, "runs", "one", "settings.json")}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("argv: %v want %v", got, want)
	}
	if _, err := os.Stat(filepath.Join(home, "runs", "one", "srt-settings.json")); err != nil {
		t.Fatal(err)
	}
	env, err := os.ReadFile(envOut) //nolint:gosec // test-owned output path
	if err != nil || !strings.Contains(string(env), "FAKECLAUDE_ENV_OUT=") {
		t.Fatalf("env: %v %s", err, env)
	}
	if strings.Contains(string(env), "GITHUB_TOKEN=") || strings.Contains(string(env), "GH_TOKEN=") {
		t.Fatalf("tokens reached fenced SRT agent")
	}
}

func TestFencedSRTProbeChild(t *testing.T) {}

func TestRun_WrapsClaudeAfterSettingsWrite(t *testing.T) {
	home, claude, argvOut, _ := runFixture(t)
	data, err := os.ReadFile(argvOut) //nolint:gosec // test-owned output
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	want := []string{"--settings", filepath.Join(home, "runs", "one", "srt-settings.json"), "--", claude, "-p", "--output-format", "stream-json", "--verbose", "--settings", filepath.Join(home, "runs", "one", "settings.json")}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("argv %v want %v", got, want)
	}
}
func TestRun_StripsGitHubTokens(t *testing.T) {
	_, _, _, out := runFixture(t, "GITHUB_TOKEN=secret", "GH_TOKEN=secret")
	data, err := os.ReadFile(out) //nolint:gosec // test-owned output
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "GITHUB_TOKEN=") || strings.Contains(string(data), "GH_TOKEN=") {
		t.Fatalf("tokens reached wrapped process")
	}
}

// TestRun_SetsClaudeCodeTmpdirByDefault is the factory#99 regression test:
// when a caller does not supply its own host.WithEnv (the production
// path -- see internal/pipeline/executor.go), Run must set
// CLAUDE_CODE_TMPDIR to a directory under the same state directory
// WriteSettings lists in allowWrite. Claude Code's -p mode
// unconditionally tries to mkdir a fixed /tmp/claude on startup;
// without this override that fails with EROFS under srt's generated
// policy, before producing any output. Running the same RunID twice
// also proves Run never reuses a stale directory from a prior
// invocation, and that it cleans each one up once the process exits.
func TestRun_SetsClaudeCodeTmpdirByDefault(t *testing.T) {
	home := t.TempDir()
	home, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	srtBin := filepath.Join(bin, "srt")
	build := exec.Command("go", "build", "-o", srtBin, "./testdata/fakesrt") //nolint:gosec // fixed test binary build
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build fake: %v %s", err, out)
	}
	for _, name := range []string{"node", "bwrap", "socat", "rg"} {
		body := "#!/bin/sh\nexit 0\n"
		if name == "node" {
			body = "#!/bin/sh\necho v22.12.0\n"
		}
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0700); err != nil { //nolint:gosec // test executable
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	claude := filepath.Join(bin, "claude")
	// Dumps only CLAUDE_CODE_TMPDIR via shell variable expansion (a sh
	// builtin), not the external "env" command: PATH above is scoped to
	// bin, which has no coreutils, so "env" would fail silently and
	// leave the dump empty regardless of what Run actually set.
	script := "#!/bin/sh\nif [ \"$1\" = --version ]; then echo v1; exit 0; fi\necho \"CLAUDE_CODE_TMPDIR=$CLAUDE_CODE_TMPDIR\" > \"$FAKECLAUDE_ENV_OUT\"\necho '{\"type\":\"result\",\"result\":\"done\"}'\n"
	if err := os.WriteFile(claude, []byte(script), 0700); err != nil { //nolint:gosec // test executable
		t.Fatal(err)
	}

	runOnce := func(runID string) string {
		t.Helper()
		work := filepath.Join(home, "worktrees", runID)
		if err := os.MkdirAll(work, 0700); err != nil {
			t.Fatal(err)
		}
		envOut := filepath.Join(home, runID+"-env.txt")
		// No host.WithEnv here: exercises the default (production) path.
		e, err := New(blobs{}, home, []string{"api.anthropic.com"}, host.WithClaudePath(claude))
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv("FAKECLAUDE_ENV_OUT", envOut)
		if _, err := e.Run(context.Background(), core.StepInput{RunID: runID, StepID: "step", AttemptID: "attempt", WorkDir: work, Prompt: "hello"}); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(envOut) //nolint:gosec // test-owned output
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			if val, ok := strings.CutPrefix(line, "CLAUDE_CODE_TMPDIR="); ok {
				return val
			}
		}
		t.Fatal("CLAUDE_CODE_TMPDIR not set in child env")
		return ""
	}

	dirFirst := runOnce("one")
	dirSecond := runOnce("one") // same RunID again: must not reuse a stale directory

	if dirFirst == "" || dirSecond == "" {
		t.Fatalf("empty CLAUDE_CODE_TMPDIR: first=%q second=%q", dirFirst, dirSecond)
	}
	if dirFirst == dirSecond {
		t.Fatalf("CLAUDE_CODE_TMPDIR reused across invocations instead of being fresh each time: both got %q", dirFirst)
	}
	resolvedCfg, err := filepath.EvalSymlinks(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{dirFirst, dirSecond} {
		if !strings.HasPrefix(dir, resolvedCfg+string(filepath.Separator)) {
			t.Fatalf("CLAUDE_CODE_TMPDIR %q not under state dir %q", dir, resolvedCfg)
		}
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("CLAUDE_CODE_TMPDIR %q not cleaned up after Run returned: err=%v", dir, err)
		}
	}
}

// TestRun_PreservesOperatorClaudeCodeTmpdir is a factory#99 review-round-1
// regression test: if CLAUDE_CODE_TMPDIR is already set in the operator's
// own environment when no caller host.WithEnv is supplied, Run must pass
// that value through unchanged and must never create, touch, or clean up
// anything under it -- it is not ours to manage. Appending our own value
// to os.Environ() would otherwise win (exec.Cmd.Env keeps the last
// occurrence of a duplicate key), silently discarding the operator's path.
func TestRun_PreservesOperatorClaudeCodeTmpdir(t *testing.T) {
	home := t.TempDir()
	home, err := filepath.EvalSymlinks(home)
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	srtBin := filepath.Join(bin, "srt")
	build := exec.Command("go", "build", "-o", srtBin, "./testdata/fakesrt") //nolint:gosec // fixed test binary build
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build fake: %v %s", err, out)
	}
	for _, name := range []string{"node", "bwrap", "socat", "rg"} {
		body := "#!/bin/sh\nexit 0\n"
		if name == "node" {
			body = "#!/bin/sh\necho v22.12.0\n"
		}
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0700); err != nil { //nolint:gosec // test executable
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	claude := filepath.Join(bin, "claude")
	script := "#!/bin/sh\nif [ \"$1\" = --version ]; then echo v1; exit 0; fi\necho \"CLAUDE_CODE_TMPDIR=$CLAUDE_CODE_TMPDIR\" > \"$FAKECLAUDE_ENV_OUT\"\necho '{\"type\":\"result\",\"result\":\"done\"}'\n"
	if err := os.WriteFile(claude, []byte(script), 0700); err != nil { //nolint:gosec // test executable
		t.Fatal(err)
	}

	operatorTmp := t.TempDir() // deliberately not under CLAUDE_CONFIG_DIR: the operator manages it, not Run
	marker := filepath.Join(operatorTmp, "marker.txt")
	if err := os.WriteFile(marker, []byte("operator-owned"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_CODE_TMPDIR", operatorTmp)

	work := filepath.Join(home, "worktrees", "one")
	if err := os.MkdirAll(work, 0700); err != nil {
		t.Fatal(err)
	}
	envOut := filepath.Join(home, "env.txt")
	t.Setenv("FAKECLAUDE_ENV_OUT", envOut)
	e, err := New(blobs{}, home, []string{"api.anthropic.com"}, host.WithClaudePath(claude))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Run(context.Background(), core.StepInput{RunID: "one", StepID: "step", AttemptID: "attempt", WorkDir: work, Prompt: "hello"}); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(envOut) //nolint:gosec // test-owned output
	if err != nil {
		t.Fatal(err)
	}
	var got string
	for _, line := range strings.Split(string(data), "\n") {
		if val, ok := strings.CutPrefix(line, "CLAUDE_CODE_TMPDIR="); ok {
			got = val
		}
	}
	if got != operatorTmp {
		t.Fatalf("CLAUDE_CODE_TMPDIR passed to child: got %q, want operator's own %q", got, operatorTmp)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("operator-owned marker file disturbed: %v", err)
	}
}

// TestClaudeCodeTmpdirDefault_FreshPrivateAndCleanedUp unit-tests the
// helper directly: each call must return a fresh (never reused), 0700
// directory under the resolved state dir, and the returned cleanup
// func must remove it.
func TestClaudeCodeTmpdirDefault_FreshPrivateAndCleanedUp(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	resolvedCfg, err := filepath.EvalSymlinks(cfg)
	if err != nil {
		t.Fatal(err)
	}

	dirOne, cleanupOne, err := claudeCodeTmpdirDefault()
	if err != nil {
		t.Fatal(err)
	}
	dirTwo, cleanupTwo, err := claudeCodeTmpdirDefault()
	if err != nil {
		t.Fatal(err)
	}
	if dirOne == dirTwo {
		t.Fatalf("two calls returned the same directory: %q", dirOne)
	}
	for _, dir := range []string{dirOne, dirTwo} {
		if !strings.HasPrefix(dir, resolvedCfg+string(filepath.Separator)) {
			t.Fatalf("CLAUDE_CODE_TMPDIR %q not under state dir %q", dir, resolvedCfg)
		}
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatalf("directory missing before cleanup: %v", err)
		}
		if !info.IsDir() {
			t.Fatalf("%q is not a directory", dir)
		}
		if info.Mode().Perm() != 0700 {
			t.Fatalf("%q mode %v, want 0700", dir, info.Mode().Perm())
		}
	}

	cleanupOne()
	cleanupTwo()
	for _, dir := range []string{dirOne, dirTwo} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("%q still exists after cleanup: err=%v", dir, err)
		}
	}
}
