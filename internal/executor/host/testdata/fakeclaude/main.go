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
	"io"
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

	if stdinOut := os.Getenv("FAKECLAUDE_STDIN_OUT"); stdinOut != "" {
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			fmt.Fprintln(os.Stderr, "fakeclaude: reading stdin:", err)
		} else if err := os.WriteFile(stdinOut, data, 0o600); err != nil {
			fmt.Fprintln(os.Stderr, "fakeclaude: writing stdin-out:", err)
		}
	}

	if cwdOut := os.Getenv("FAKECLAUDE_CWD_OUT"); cwdOut != "" {
		wd, err := os.Getwd()
		if err != nil {
			fmt.Fprintln(os.Stderr, "fakeclaude: getting cwd:", err)
		} else if err := os.WriteFile(cwdOut, []byte(wd), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, "fakeclaude: writing cwd-out:", err)
		}
	}

	if line := os.Getenv("FAKECLAUDE_WRITE_ON_TERM"); line != "" {
		installWriteOnTerm(line)
	}

	if os.Getenv("FAKECLAUDE_IGNORE_TERM") == "1" {
		signal.Ignore(syscall.SIGTERM)
	}

	if os.Getenv("FAKECLAUDE_SPAWN_CHILD") == "1" {
		spawnChild()
	}

	if os.Getenv("FAKECLAUDE_SPAWN_DETACHED_CHILD") == "1" {
		spawnDetachedChild()
	}

	if os.Getenv("FAKECLAUDE_DUMP_ENV") == "1" {
		return dumpEnv()
	}

	return runScript()
}

// installWriteOnTerm catches (rather than the default-terminates-on)
// SIGTERM: on receipt, it writes line to stdout and exits immediately,
// simulating a CLI that produces one last bit of output right as it is
// being torn down by a stop request. Used to verify Run never loses
// output that was emitted right up to the moment the process died.
func installWriteOnTerm(line string) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGTERM)
	go func() {
		<-ch
		fmt.Println(line)
		os.Exit(0)
	}()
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

	// Keeps writing short stdout lines well past any typical kernel pipe
	// buffer, ignoring SIGPIPE and retrying a failed write forever
	// instead of giving up, so this process can only ever stop if
	// something still drains stdout or stops it outright -- used to
	// verify that a reader which has stopped draining does not leave
	// this process stuck unable to finish.
	if n := os.Getenv("FAKECLAUDE_KEEP_WRITING_LINES"); n != "" {
		signal.Ignore(syscall.SIGPIPE)
		if count, err := strconv.Atoi(n); err == nil {
			for i := 0; i < count; i++ {
				line := fmt.Sprintf("keep-writing-%d-%s\n", i, strings.Repeat("x", 80))
				for {
					_, writeErr := io.WriteString(w, line)
					if writeErr == nil {
						writeErr = w.Flush()
					}
					if writeErr == nil {
						break
					}
					time.Sleep(10 * time.Millisecond)
				}
			}
		}
	}

	// Written with no trailing newline, simulating a process that was
	// killed (or otherwise closed stdout) mid-line, leaving a final
	// incomplete fragment behind.
	if partial := os.Getenv("FAKECLAUDE_TRAILING_PARTIAL"); partial != "" {
		fmt.Fprint(w, partial)
		_ = w.Flush()
	}

	// Sleeping here (after writing the script's own lines, rather than
	// before) lets a test emit some output immediately and then go idle,
	// so a signal that arrives during the sleep has real, already-written
	// output sitting in the pipe for the reading side to still be
	// draining when it lands.
	if sleepStr := os.Getenv("FAKECLAUDE_SLEEP"); sleepStr != "" {
		if d, err := time.ParseDuration(sleepStr); err == nil {
			time.Sleep(d)
		}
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
//
// The child deliberately does not also ignore SIGTERM, even though this
// process (its parent) may be asked to: this process stays alive on
// SIGTERM (that's the point of FAKECLAUDE_IGNORE_TERM, exercising the
// executor's SIGKILL path), so it is still running, and still able to
// reap its own child the moment that child dies on the group's initial
// SIGTERM, well before this process itself is later SIGKILLed. Without
// this, both processes would only die together on SIGKILL, and whichever
// dies microseconds first orphans the other — which then needs some
// ancestor further up the host's process tree to reap it, at whatever
// pace that ancestor happens to get around to it. That reap latency is
// not part of the grace-period contract TestRun_CancelKillsWholeTree
// measures, and on a busy host it can run to seconds.
func spawnChild() {
	self, err := os.Executable()
	if err != nil {
		self = os.Args[0]
	}
	env := append(os.Environ(), "FAKECLAUDE_SPAWN_CHILD=0", "FAKECLAUDE_IGNORE_TERM=0")
	cmd := exec.Command(self) //nolint:gosec // self-reexec as a tracked grandchild; fixed, harness-controlled env, no attacker-controlled input
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "fakeclaude: spawning child:", err)
		return
	}
	go func() { _ = cmd.Wait() }()
	fmt.Printf(`{"type":"spawned_child","pid":%d}`+"\n", cmd.Process.Pid)
}

// spawnDetachedChild re-execs this binary as a background grandchild
// that inherits this process's stdout/stderr file descriptors
// directly -- unlike spawnChild's tracked grandchild, which gets its
// own /dev/null -- then returns without waiting for it. Used to verify
// Run does not hang, or exceed its timeout, when a lingering
// grandchild still holds a pipe end open after the direct process has
// already exited.
func spawnDetachedChild() {
	self, err := os.Executable()
	if err != nil {
		self = os.Args[0]
	}
	env := append(os.Environ(), "FAKECLAUDE_SPAWN_DETACHED_CHILD=0", "FAKECLAUDE_SLEEP=30s")
	cmd := exec.Command(self) //nolint:gosec // self-reexec as a background grandchild; fixed, harness-controlled env, no attacker-controlled input
	cmd.Env = env
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "fakeclaude: spawning detached child:", err)
		return
	}
	fmt.Printf(`{"type":"spawned_detached_child","pid":%d}`+"\n", cmd.Process.Pid)
}
