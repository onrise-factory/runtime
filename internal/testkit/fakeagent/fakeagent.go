// Package fakeagent is a fake agent CLI shared by tests: it stands in for
// a real agent CLI such as claude. Run is importable so a test binary (for
// example spike/cmd/recovery, via argv0 dispatch) can play the fake agent
// itself; cmd/fakeagent is a thin wrapper that builds it as its own binary.
package fakeagent

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/onrise-factory/runtime/internal/procs"
)

// Run implements the fakeagent binary's behavior against args (excluding
// the program name) and stdout. Invoked with -worktree, it edits one
// file, starts exactly one child (self, in child mode), sleeps, and
// exits with that child's exit code. Invoked without -worktree (child
// mode), it just sleeps for -sleep and exits with -exit's value.
//
// The file edit and the child spawn happen before any structured JSONL
// line is written, and every JSONL write after that is best-effort
// (errors are logged to stderr, not treated as fatal): a real SIGKILL of
// whatever started this process closes this process's stdout pipe out
// from under it, and this agent's real work -- the edit, the child it
// starts -- must not depend on that pipe staying open, or on winning a
// race against how fast the kill lands.
//
// With -script, or with ScriptEnv set, it follows a JSON script instead
// (see RunScript). ScriptEnv is honoured whatever the other arguments are,
// so the fake agent can be installed under a real CLI's name.
func Run(args []string, stdout io.Writer) int {
	if path := scriptPath(args); path != "" {
		return RunScript(path, "", stdout, os.Stderr)
	}
	fs := flag.NewFlagSet("fakeagent", flag.ContinueOnError)
	worktree := fs.String("worktree", "", "worktree directory to edit a file in (agent mode)")
	editRole := fs.String("edit-role", "", "optional test fixture writer role")
	sleep := fs.Duration("sleep", 0, "duration to sleep before proceeding")
	childSleep := fs.Duration("child-sleep", 0, "duration the spawned child sleeps (agent mode)")
	childExit := fs.Int("child-exit", 0, "exit code the spawned child uses (agent mode)")
	childRecordDir := fs.String("child-record-dir", "", "directory for the owned child identity")
	childIdentityPath := fs.String("child-identity-path", "", "identity record written by child before sleeping")
	exitCode := fs.Int("exit", 0, "exit code this process uses (child mode)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	if *worktree == "" {
		if *childIdentityPath != "" {
			id, err := procs.DefaultLookup(os.Getpid())
			if err != nil {
				return 1
			}
			data, err := json.Marshal(id)
			if err != nil {
				return 1
			}
			tmp := *childIdentityPath + ".tmp"
			if err := os.WriteFile(tmp, data, 0o600); err != nil {
				return 1
			}
			if err := os.Rename(tmp, *childIdentityPath); err != nil {
				return 1
			}
		}
		time.Sleep(*sleep)
		return *exitCode
	}

	enc := json.NewEncoder(stdout)

	editedPath, err := editOneFile(*worktree, *editRole)
	if err != nil {
		_, _ = fmt.Fprintf(stdout, "error editing file: %v\n", err)
		return 1
	}

	self, err := os.Executable()
	if err != nil {
		self = os.Args[0]
	}
	cmd := exec.Command(self, //nolint:gosec // self-reexec as its own child (agent mode) with fixed flag names and harness-controlled values
		fmt.Sprintf("-sleep=%s", childSleep.String()),
		fmt.Sprintf("-exit=%d", *childExit),
	)
	if *childRecordDir != "" {
		cmd.Args = append(cmd.Args, "-child-identity-path="+filepath.Join(*childRecordDir, fmt.Sprintf("child-%d.json", os.Getpid())))
	}
	if err := cmd.Start(); err != nil {
		return 1
	}

	logAction(enc, map[string]any{"action": "edit_file", "path": editedPath})
	logAction(enc, map[string]any{"action": "spawn_child", "pid": cmd.Process.Pid})

	time.Sleep(*sleep)
	logAction(enc, map[string]any{"action": "sleep", "duration": sleep.String()})

	code := 0
	if err := cmd.Wait(); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			return 1
		}
		code = exitErr.ExitCode()
	}
	logAction(enc, map[string]any{"action": "child_exited", "pid": cmd.Process.Pid, "code": code})

	return code
}

// logAction writes one best-effort structured-log line: a failure (e.g.
// the reader died, closing this process's stdout pipe) is reported to
// stderr, not treated as fatal, since by the time this is called the
// action it describes has already really happened.
func logAction(enc *json.Encoder, action map[string]any) {
	if err := enc.Encode(action); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "fakeagent: logging %v: %v\n", action["action"], err)
	}
}

func editOneFile(worktree, role string) (string, error) {
	path := filepath.Join(worktree, "agent-edit.txt")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // worktree is the caller-controlled per-iteration ONRISE_HOME subdirectory, never external input
	if err != nil {
		return "", err
	}
	line := fmt.Sprintf("edited at %s\n", time.Now().UTC().Format(time.RFC3339Nano))
	if role == "original" || role == "replay" {
		line = fmt.Sprintf("edited by %s\n", role)
	}
	if _, err := f.WriteString(line); err != nil {
		_ = f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	return path, nil
}

// scriptPath returns the script named by a -script flag, else by ScriptEnv,
// else "".
func scriptPath(args []string) string {
	fs := flag.NewFlagSet("fakeagent", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	script := fs.String("script", "", "path to a JSON script to follow")
	if fs.Parse(args) == nil && *script != "" {
		return *script
	}
	return os.Getenv(ScriptEnv)
}
