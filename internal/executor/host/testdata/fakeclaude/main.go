// Command fakeclaude stands in for the real `claude` CLI in
// internal/executor/host's tests. host.Executor always starts the real
// claude with the same fixed argv ("-p --output-format stream-json
// --verbose") it would use in production, so there is no room on that
// argv for test-specific flags; every test-controlled behavior here comes
// from an environment variable instead (mirroring the
// internal/testkit/fakeagent ScriptEnv idiom). fakeclaude never makes a
// network call.
package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func main() {
	os.Exit(run())
}

func run() int {
	if len(os.Args) >= 2 && os.Args[1] == "--version" {
		fmt.Println(versionString())
		return 0
	}

	if argvOut := os.Getenv("FAKECLAUDE_ARGV_OUT"); argvOut != "" {
		if err := os.WriteFile(argvOut, []byte(strings.Join(os.Args[1:], "\n")), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, "fakeclaude: writing argv-out:", err)
		}
	}

	if os.Getenv("FAKECLAUDE_IGNORE_TERM") == "1" {
		signal.Ignore(syscall.SIGTERM)
	}

	if os.Getenv("FAKECLAUDE_SPAWN_CHILD") == "1" {
		spawnChild()
	}

	if os.Getenv("FAKECLAUDE_DUMP_ENV") == "1" {
		return dumpEnv()
	}

	if sleepStr := os.Getenv("FAKECLAUDE_SLEEP"); sleepStr != "" {
		if d, err := time.ParseDuration(sleepStr); err == nil {
			time.Sleep(d)
		}
	}

	return runScript()
}

func versionString() string {
	if v := os.Getenv("FAKECLAUDE_VERSION_STRING"); v != "" {
		return v
	}
	return "fakeclaude-test-version"
}

// fakeScript is the JSON document FAKECLAUDE_SCRIPT points at. Lines are
// written to stdout verbatim, one per line, so a deliberately-invalid-JSON
// entry is just a string that isn't valid JSON, and a result-event entry
// is a string the test built with encoding/json itself.
type fakeScript struct {
	Lines  []string `json:"lines"`
	Stderr []string `json:"stderr"`
}

func runScript() int {
	var script fakeScript
	if path := os.Getenv("FAKECLAUDE_SCRIPT"); path != "" {
		data, err := os.ReadFile(path) //nolint:gosec // the script path is chosen by the test that runs this fake CLI
		if err != nil {
			fmt.Fprintln(os.Stderr, "fakeclaude: reading script:", err)
			return 1
		}
		if err := json.Unmarshal(data, &script); err != nil {
			fmt.Fprintln(os.Stderr, "fakeclaude: parsing script:", err)
			return 1
		}
	}

	var delay time.Duration
	if d := os.Getenv("FAKECLAUDE_EMIT_DELAY"); d != "" {
		if parsed, err := time.ParseDuration(d); err == nil {
			delay = parsed
		}
	}

	w := bufio.NewWriter(os.Stdout)
	for _, line := range script.Lines {
		if delay > 0 {
			time.Sleep(delay)
		}
		fmt.Fprintln(w, line)
		_ = w.Flush()
	}

	for _, line := range script.Stderr {
		fmt.Fprintln(os.Stderr, line)
	}

	exit := 0
	if e := os.Getenv("FAKECLAUDE_EXIT"); e != "" {
		if v, err := strconv.Atoi(e); err == nil {
			exit = v
		}
	}
	return exit
}

// dumpEnv ignores FAKECLAUDE_SCRIPT and instead prints every inherited
// environment variable as its own raw stdout line, then a synthetic
// successful result line, so the run still "succeeds" cleanly (used to
// verify GITHUB_TOKEN/GH_TOKEN stripping).
func dumpEnv() int {
	for _, kv := range os.Environ() {
		fmt.Println(kv)
	}
	result := map[string]any{
		"type":       "result",
		"subtype":    "success",
		"is_error":   false,
		"result":     "env dumped",
		"session_id": "fakeclaude-dump-env",
	}
	b, _ := json.Marshal(result)
	fmt.Println(string(b))
	return 0
}

// spawnChild self-re-execs a tracked grandchild (same idiom as
// internal/testkit/fakeagent) that inherits this process's environment,
// so it sleeps the same FAKECLAUDE_SLEEP duration, letting
// TestRun_CancelKillsWholeTree verify the whole process tree — not just
// the directly-started process — is gone after Run returns.
func spawnChild() {
	self, err := os.Executable()
	if err != nil {
		self = os.Args[0]
	}
	env := append(os.Environ(), "FAKECLAUDE_SPAWN_CHILD=0")
	cmd := exec.Command(self) //nolint:gosec // self-reexec as a tracked grandchild; fixed, harness-controlled env, no attacker-controlled input
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "fakeclaude: spawning child:", err)
		return
	}
	fmt.Printf(`{"type":"spawned_child","pid":%d}`+"\n", cmd.Process.Pid)
}
