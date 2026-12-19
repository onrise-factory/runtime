//go:build unix

package e2e

import (
	"bufio"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/testkit/fakeagent"
)

// failOnPurposeEnv names the file TestHarnessFailsOnPurpose writes what it
// started to. That test runs only when this is set.
const failOnPurposeEnv = "ONRISE_E2E_FAIL_ON_PURPOSE"

type leftovers struct {
	Root      string `json:"root"`
	GitHubURL string `json:"github_url"`
	PIDs      []int  `json:"pids"`
}

// TestHarnessFailsOnPurpose starts a long-running agent with a child of its
// own, records what it started, and fails. TestHarnessCleansUpAfterFailure
// runs it in a separate process and checks that nothing is left behind.
func TestHarnessFailsOnPurpose(t *testing.T) {
	stateFile := os.Getenv(failOnPurposeEnv)
	if stateFile == "" {
		t.Skip("runs only from TestHarnessCleansUpAfterFailure")
	}
	e := New(t)
	script := e.WriteScript(fakeagent.Script{Steps: []fakeagent.Step{
		{Kind: fakeagent.StepSpawn, Duration: "1m"},
		{Kind: fakeagent.StepSleep, Duration: "1m"},
	}})
	cmd := e.Command([]string{fakeagent.ScriptEnv + "=" + script}, "claude")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	e.Start(cmd)
	sc := bufio.NewScanner(stdout)
	var spawned fakeagent.SpawnResult
	if !sc.Scan() || json.Unmarshal(sc.Bytes(), &spawned) != nil || spawned.PID == 0 {
		t.Fatalf("agent did not report its child: %q", sc.Text())
	}
	data, err := json.Marshal(leftovers{Root: e.Root, GitHubURL: e.GitHub.URL, PIDs: []int{cmd.Process.Pid, spawned.PID}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stateFile, data, 0o600); err != nil { //nolint:gosec // test-only: the path the outer test chose under its temp directory
		t.Fatal(err)
	}
	t.Fatal("failing on purpose")
}

func TestHarnessCleansUpAfterFailure(t *testing.T) {
	stateFile := filepath.Join(t.TempDir(), "leftovers.json")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(self, "-test.run=^TestHarnessFailsOnPurpose$", "-test.count=1") //nolint:gosec // test-only: re-runs this test binary
	cmd.Env = append(os.Environ(), failOnPurposeEnv+"="+stateFile, binDirEnv+"="+binDir)
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "failing on purpose") {
		t.Fatalf("inner test did not fail on purpose: err=%v\n%s", err, out)
	}
	data, err := os.ReadFile(stateFile) //nolint:gosec // test-only: a path under this test's own temp directory
	if err != nil {
		t.Fatalf("inner test recorded nothing: %v\n%s", err, out)
	}
	var left leftovers
	if err := json.Unmarshal(data, &left); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(left.Root); !os.IsNotExist(err) {
		t.Errorf("temporary directory %s still exists (stat err = %v)", left.Root, err)
	}
	if resp, err := http.Get(left.GitHubURL + "/comments"); err == nil { //nolint:gosec // test-only: the loopback address the inner test used
		_ = resp.Body.Close()
		t.Errorf("fake GitHub at %s still answers", left.GitHubURL)
	}
	for _, pid := range left.PIDs {
		if !processGone(pid, 5*time.Second) {
			t.Errorf("process %d is still running", pid)
		}
	}
}

// processGone reports whether pid has exited (a zombie waiting to be reaped
// by init counts as exited) within timeout.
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

	// onrise and the agent both get exactly this environment.
	for _, kv := range e.Environ() {
		key, value, _ := strings.Cut(kv, "=")
		if strings.Contains(value, "must-not-leak") {
			t.Errorf("environment carries %s", key)
		}
		if u, err := url.Parse(value); err == nil && u.Host != "" && !net.ParseIP(u.Hostname()).IsLoopback() {
			t.Errorf("%s points off the machine: %s", key, value)
		}
	}
	if !strings.HasPrefix(e.GitHub.URL, "http://127.0.0.1:") || !strings.HasPrefix(e.RepoURL, "file://") {
		t.Errorf("fake GitHub at %s and repository at %s, want 127.0.0.1 and file://", e.GitHub.URL, e.RepoURL)
	}

	// What the agent and anything it starts actually see.
	script := e.WriteScript(fakeagent.Script{Steps: []fakeagent.Step{
		{Kind: fakeagent.StepSpawn, Args: []string{"sh", "-c", "env > agent-env.txt"}, Wait: true},
	}})
	if res := e.Claude(script); res.Code != 0 {
		t.Fatalf("claude exit = %d, stderr: %s", res.Code, res.Stderr)
	}
	seen, err := os.ReadFile(filepath.Join(e.WorkDir, "agent-env.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(seen), "must-not-leak") {
		t.Errorf("agent environment carries a credential:\n%s", seen)
	}
}
