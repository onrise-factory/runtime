//go:build unix

// Package e2e drives the built onrise binary against fakes only: a scripted
// fake agent installed as claude, a fake GitHub server on loopback, a bare
// repository reached by file:// and a temporary ONRISE_HOME. Each scenario
// starts from New and adds its own steps.
package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/testkit/fakeagent"
	"github.com/onrise-factory/runtime/internal/testkit/fakegithub"
)

// binDirEnv lets a re-executed copy of this test binary reuse the binaries
// its parent already built.
const binDirEnv = "ONRISE_E2E_BIN_DIR"

// commandTimeout bounds every command a scenario runs.
const commandTimeout = 30 * time.Second

// credentialVars must never reach onrise or the agent.
var credentialVars = []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY", "GH_TOKEN", "GITHUB_TOKEN"}

// binDir holds onrise and fakeagent, built once per test binary.
var binDir string

func TestMain(m *testing.M) {
	if binDir = os.Getenv(binDirEnv); binDir != "" {
		os.Exit(m.Run())
	}
	dir, err := os.MkdirTemp("", "onrise-e2e-bin-")
	if err == nil {
		build := exec.Command("go", "build", "-o", dir+string(os.PathSeparator), //nolint:gosec // test-only: fixed packages into a fresh temp directory
			"github.com/onrise-factory/runtime/cmd/onrise",
			"github.com/onrise-factory/runtime/internal/testkit/fakeagent/cmd/fakeagent")
		var out []byte
		if out, err = build.CombinedOutput(); err != nil {
			err = fmt.Errorf("build e2e binaries: %w\n%s", err, out)
		}
	}
	code := 1
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
	} else {
		binDir = dir
		code = m.Run()
	}
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// Env is one isolated environment. Everything it creates lives under Root
// and is removed, and every process it started is killed, when the test
// ends, whether it passed or failed.
type Env struct {
	Root     string             // removed at cleanup
	Home     string             // ONRISE_HOME
	UserHome string             // HOME, so no real user configuration is read
	BinDir   string             // first on PATH; holds claude
	RepoDir  string             // the bare repository
	RepoURL  string             // file:// URL of RepoDir
	WorkDir  string             // a clone of RepoURL; commands run here
	GitHub   *fakegithub.Server // fake GitHub on 127.0.0.1

	t    testing.TB
	env  []string
	mu   sync.Mutex
	cmds []*exec.Cmd
}

// New builds an Env and registers its cleanup on t.
func New(t testing.TB) *Env {
	t.Helper()
	root := t.TempDir()
	e := &Env{
		Root:     root,
		Home:     filepath.Join(root, "onrise-home"),
		UserHome: filepath.Join(root, "user-home"),
		BinDir:   filepath.Join(root, "bin"),
		RepoDir:  filepath.Join(root, "remote.git"),
		WorkDir:  filepath.Join(root, "work"),
		t:        t,
	}
	e.RepoURL = "file://" + e.RepoDir
	for _, dir := range []string{e.Home, e.UserHome, e.BinDir, filepath.Join(root, "tmp")} {
		if err := os.MkdirAll(dir, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(binDir, "fakeagent"), filepath.Join(e.BinDir, "claude")); err != nil {
		t.Fatal(err)
	}

	gh, err := fakegithub.Listen("127.0.0.1:0", filepath.Join(root, "github.log.jsonl"))
	if err != nil {
		t.Fatalf("start fake GitHub: %v", err)
	}
	e.GitHub = gh
	t.Cleanup(func() { _ = gh.Close() })
	t.Cleanup(e.killAll) // runs before the server closes and the directories go

	e.env = e.buildEnviron()
	e.Git(root, "init", "--quiet", "--bare", "--initial-branch=main", e.RepoDir)
	e.Git(root, "clone", "--quiet", e.RepoURL, e.WorkDir)
	if err := os.WriteFile(filepath.Join(e.WorkDir, "README.md"), []byte("e2e fixture\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.Git(e.WorkDir, "add", "README.md")
	e.Git(e.WorkDir, "commit", "--quiet", "-m", "initial commit")
	e.Git(e.WorkDir, "push", "--quiet", "origin", "HEAD:main")
	return e
}

// buildEnviron starts from an empty environment and adds only what the
// fakes need, so no credential or real endpoint from the test runner leaks
// in. Every proxy points at a closed loopback port, so a client that tries
// to leave the machine fails instead of reaching the network.
func (e *Env) buildEnviron() []string {
	const deadProxy = "http://127.0.0.1:9"
	return []string{
		"PATH=" + e.BinDir + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + e.UserHome,
		"TMPDIR=" + filepath.Join(e.Root, "tmp"),
		"LANG=C",
		"ONRISE_HOME=" + e.Home,
		"GITHUB_API_URL=" + e.GitHub.URL,
		"HTTP_PROXY=" + deadProxy, "HTTPS_PROXY=" + deadProxy, "ALL_PROXY=" + deadProxy,
		"http_proxy=" + deadProxy, "https_proxy=" + deadProxy, "all_proxy=" + deadProxy,
		"NO_PROXY=127.0.0.1,localhost", "no_proxy=127.0.0.1,localhost",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=onrise-e2e", "GIT_AUTHOR_EMAIL=e2e@example.invalid",
		"GIT_COMMITTER_NAME=onrise-e2e", "GIT_COMMITTER_EMAIL=e2e@example.invalid",
	}
}

// Environ returns a copy of the environment every command gets.
func (e *Env) Environ() []string { return append([]string(nil), e.env...) }

// Result is a finished command.
type Result struct {
	Code           int
	Stdout, Stderr string
}

// Command prepares name, found on the Env's PATH, to run in WorkDir with the
// Env's environment plus extra, in its own process group so cleanup can
// kill everything it starts.
func (e *Env) Command(extra []string, name string, args ...string) *exec.Cmd {
	e.t.Helper()
	path, err := e.lookPath(name)
	if err != nil {
		e.t.Fatal(err)
	}
	cmd := exec.Command(path, args...) //nolint:gosec // test-only: path is a binary on the harness's own PATH
	cmd.Dir = e.WorkDir
	cmd.Env = append(e.Environ(), extra...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// A child left running by the command may hold its output pipes open;
	// do not wait for it once the command itself has exited.
	cmd.WaitDelay = time.Second
	return cmd
}

// Start starts cmd and tracks it for cleanup.
func (e *Env) Start(cmd *exec.Cmd) {
	e.t.Helper()
	if err := cmd.Start(); err != nil {
		e.t.Fatalf("start %s: %v", cmd.Path, err)
	}
	e.mu.Lock()
	e.cmds = append(e.cmds, cmd)
	e.mu.Unlock()
}

// Run runs name to completion, or kills it after commandTimeout.
func (e *Env) Run(extra []string, name string, args ...string) Result {
	e.t.Helper()
	cmd := e.Command(extra, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	e.Start(cmd)
	timer := time.AfterFunc(commandTimeout, func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	err := cmd.Wait()
	timer.Stop()
	if exitErr := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exitErr) {
		e.t.Fatalf("run %s: %v", name, err)
	}
	return Result{Code: cmd.ProcessState.ExitCode(), Stdout: stdout.String(), Stderr: stderr.String()}
}

// Onrise runs the onrise binary built for this test binary.
func (e *Env) Onrise(args ...string) Result {
	e.t.Helper()
	return e.Run(nil, filepath.Join(binDir, "onrise"), args...)
}

// Claude runs the fake claude from PATH following script.
func (e *Env) Claude(script string, args ...string) Result {
	e.t.Helper()
	return e.Run([]string{fakeagent.ScriptEnv + "=" + script}, "claude", args...)
}

// WriteScript stores s under Root and returns its path.
func (e *Env) WriteScript(s fakeagent.Script) string {
	e.t.Helper()
	data, err := json.Marshal(s)
	f, ferr := os.CreateTemp(e.Root, "script-*.json")
	if err = errors.Join(err, ferr); err == nil {
		_, err = f.Write(data)
		err = errors.Join(err, f.Close())
	}
	if err != nil {
		e.t.Fatal(err)
	}
	return f.Name()
}

// Git runs git in dir and fails the test if it fails.
func (e *Env) Git(dir string, args ...string) string {
	e.t.Helper()
	cmd := e.Command(nil, "git", args...)
	cmd.Dir = dir
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	e.Start(cmd)
	if err := cmd.Wait(); err != nil {
		e.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out.String())
	}
	return strings.TrimSpace(out.String())
}

// lookPath resolves name the way the Env's PATH does: BinDir first, then
// the runner's own PATH, which the Env's PATH continues with.
func (e *Env) lookPath(name string) (string, error) {
	if strings.Contains(name, "/") {
		return name, nil
	}
	p := filepath.Join(e.BinDir, name)
	if _, err := os.Stat(p); err == nil {
		return p, nil
	}
	return exec.LookPath(name)
}

// killAll kills the process group of every command the Env started, which
// also takes any child those commands left behind, then reaps them.
func (e *Env) killAll() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, cmd := range e.cmds {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	for _, cmd := range e.cmds {
		if cmd.ProcessState == nil {
			_ = cmd.Wait() // returns within WaitDelay once the process is dead
		}
	}
}
