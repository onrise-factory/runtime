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
)

type blobs struct{}

func (blobs) Put(_ context.Context, _ string, r io.Reader) error {
	_, err := io.Copy(io.Discard, r)
	return err
}
func (blobs) Get(context.Context, string) (io.ReadCloser, error) { return nil, core.ErrNotFound }
func (blobs) Exists(context.Context, string) (bool, error)       { return false, nil }

func runFixture(t *testing.T, envExtra ...string) (string, string, string, string) {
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
	script := "#!/bin/sh\nif [ \"$1\" = --version ]; then echo v1; exit 0; fi\nenv > \"$FAKECLAUDE_ENV_OUT\"\necho '{\"type\":\"result\",\"result\":\"done\"}'\n"
	if err := os.WriteFile(claude, []byte(script), 0700); err != nil { //nolint:gosec // test executable
		t.Fatal(err)
	}
	argvOut := filepath.Join(home, "argv.json")
	envOut := filepath.Join(home, "env.txt")
	env := append(os.Environ(), "FAKESRT_ARGV_OUT="+argvOut, "FAKECLAUDE_ENV_OUT="+envOut)
	env = append(env, envExtra...)
	e, err := New(blobs{}, home, []string{"api.anthropic.com"}, host.WithClaudePath(claude), host.WithEnv(env))
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.Run(context.Background(), core.StepInput{RunID: "one", StepID: "step", AttemptID: "attempt", WorkDir: work, Prompt: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	return home, claude, argvOut, envOut
}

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
