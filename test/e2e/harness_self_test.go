//go:build unix

package e2e

import (
	"bufio"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/testkit/fakeagent"
)

// localTB is a testing.TB whose failures and cleanups stay local, so a test
// can fail an Env on purpose and still inspect what it left behind while
// this process is alive. Fatal ends the goroutine, as it does in a test.
type localTB struct {
	testing.TB
	dir      string
	cleanups []func()
	failed   bool
}

func (f *localTB) Helper()               {}
func (f *localTB) Cleanup(fn func())     { f.cleanups = append(f.cleanups, fn) }
func (f *localTB) Errorf(string, ...any) { f.failed = true }
func (f *localTB) Fatal(...any)          { f.failed = true; runtime.Goexit() }
func (f *localTB) Fatalf(string, ...any) { f.Fatal() }
func (f *localTB) TempDir() string       { return f.dir }

// run calls body in its own goroutine, then runs the cleanups last to first.
func (f *localTB) run(body func(tb *localTB)) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			for i := len(f.cleanups) - 1; i >= 0; i-- {
				f.cleanups[i]()
			}
		}()
		body(f)
	}()
	<-done
}

func TestHarnessCleansUpAfterFailure(t *testing.T) {
	inner := &localTB{TB: t, dir: filepath.Join(t.TempDir(), "failed-test")}
	if err := os.Mkdir(inner.dir, 0o750); err != nil {
		t.Fatal(err)
	}
	inner.Cleanup(func() { _ = os.RemoveAll(inner.dir) })
	var gitHubURL, pids = "", []int(nil)
	inner.run(func(tb *localTB) {
		e := New(tb)
		gitHubURL = e.GitHub.URL
		script := e.WriteScript(fakeagent.Script{Steps: []fakeagent.Step{
			{Kind: fakeagent.StepSpawn, Duration: "1m"},
			{Kind: fakeagent.StepSleep, Duration: "1m"},
		}})
		cmd := e.Command([]string{fakeagent.ScriptEnv + "=" + script}, "claude")
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			tb.Fatal(err)
		}
		e.Start(cmd)
		sc := bufio.NewScanner(stdout)
		var spawned fakeagent.SpawnResult
		if !sc.Scan() || json.Unmarshal(sc.Bytes(), &spawned) != nil || spawned.PID == 0 {
			tb.Fatal()
		}
		pids = []int{cmd.Process.Pid, spawned.PID}
		tb.Fatal("failing on purpose")
	})

	if !inner.failed || len(pids) != 2 {
		t.Fatalf("inner test did not reach its deliberate failure (failed=%v, pids=%v)", inner.failed, pids)
	}
	if _, err := os.Stat(inner.dir); !os.IsNotExist(err) {
		t.Errorf("temporary directory %s still exists (stat err = %v)", inner.dir, err)
	}
	if resp, err := http.Get(gitHubURL + "/comments"); err == nil { //nolint:gosec // test-only: the loopback address the inner test used
		_ = resp.Body.Close()
		t.Errorf("fake GitHub at %s still answers", gitHubURL)
	}
	for _, pid := range pids {
		if !processGone(pid, 5*time.Second) {
			t.Errorf("process %d is still running", pid)
		}
	}
}

// processGone reports whether pid exits (or is a zombie) within timeout.
func processGone(pid int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for ; time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output() //nolint:gosec // test-only: fixed command, numeric pid
		if state := strings.TrimSpace(string(out)); err != nil || state == "" || strings.HasPrefix(state, "Z") {
			return true
		}
	}
	return false
}

func TestHarnessEnvironmentHasNoCredentialsAndStaysOnLoopback(t *testing.T) {
	for _, k := range credentialVars {
		t.Setenv(k, "must-not-leak")
	}
	e := New(t)
	if !strings.HasPrefix(e.GitHub.URL, "http://127.0.0.1:") || !strings.HasPrefix(e.RepoURL, "file://") {
		t.Errorf("fake GitHub at %s and repository at %s, want 127.0.0.1 and file://", e.GitHub.URL, e.RepoURL)
	}

	// A probe stands in for onrise, so Onrise itself decides what it records.
	e.OnriseBin = filepath.Join(e.Root, "onrise-probe")
	if err := os.WriteFile(e.OnriseBin, []byte("#!/bin/sh\nenv > \"$1\"\n"), 0o700); err != nil { //nolint:gosec // test-only: an executable probe under the test's temp directory
		t.Fatal(err)
	}
	onriseEnv := filepath.Join(e.Root, "onrise-env.txt")
	if res := e.Onrise(onriseEnv); res.Code != 0 {
		t.Fatalf("onrise probe exit = %d, stderr: %s", res.Code, res.Stderr)
	}
	// The fake agent: a child it starts records the environment it was given.
	script := e.WriteScript(fakeagent.Script{Steps: []fakeagent.Step{
		{Kind: fakeagent.StepSpawn, Args: []string{"sh", "-c", "env > agent-env.txt"}, Wait: true},
	}})
	if res := e.Claude(script); res.Code != 0 {
		t.Fatalf("claude exit = %d, stderr: %s", res.Code, res.Stderr)
	}

	for who, file := range map[string]string{"onrise": onriseEnv, "claude": filepath.Join(e.WorkDir, "agent-env.txt")} {
		data, err := os.ReadFile(file) //nolint:gosec // test-only: a file under the test's temp directory
		if err != nil {
			t.Fatal(err)
		}
		env := map[string]string{}
		for _, kv := range strings.Split(string(data), "\n") {
			k, v, _ := strings.Cut(kv, "=")
			env[k] = v
		}
		for _, k := range credentialVars {
			if v, ok := env[k]; ok {
				t.Errorf("%s sees %s=%s", who, k, v)
			}
		}
		for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
			if env[k] != deadProxy {
				t.Errorf("%s sees %s=%q, want %s", who, k, env[k], deadProxy)
			}
		}
		if env["GITHUB_API_URL"] != e.GitHub.URL {
			t.Errorf("%s sees GITHUB_API_URL=%q, want the fake GitHub at %s", who, env["GITHUB_API_URL"], e.GitHub.URL)
		}
	}
}
