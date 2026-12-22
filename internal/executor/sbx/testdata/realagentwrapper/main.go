// Command realagentwrapper is test tooling only. It sits first on PATH during
// TestRealSbx_NoAgentForwarded, standing in for the real "sbx" binary named
// by REALSBX_PATH. It fails closed: a "run ... --name <n>" is refused,
// without being forwarded, if that name is already recorded or already
// exists on the real sbx (checked with the real sbx's own "ls -q") or if
// that check cannot be read; otherwise the name is recorded before
// forwarding. It forwards rm, exec, policy and stop only for a sandbox name
// it has itself recorded this way, rejects every other name and every "rm
// --all", rejects every "settings" command outright, and "ls -q" prints
// only the names it recorded. This keeps the real sbx.New sweep, and every
// other call the test or the production code makes, from ever touching a
// sandbox this test did not create itself.
//
// For an "exec <name> ..." call whose arguments after <name> contain an
// exact "claude" or "codex" token (the two model launch commands the
// production code can run), it substitutes the probe script named by
// REALSBX_PROBE_SCRIPT in place of the real agent launch. Every other call,
// including the production code's own "exec <name> sh -c '<check script>'"
// call, is forwarded unchanged.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

func statePath() string {
	p := os.Getenv("REALSBX_STATE")
	if p == "" {
		fmt.Fprintln(os.Stderr, "realagentwrapper: REALSBX_STATE not set")
		os.Exit(1)
	}
	return p
}

func realSbxPath() string {
	p := os.Getenv("REALSBX_PATH")
	if p == "" {
		fmt.Fprintln(os.Stderr, "realagentwrapper: REALSBX_PATH not set")
		os.Exit(1)
	}
	return p
}

// loadNames reads the set of sandbox names this test has recorded as its
// own. A missing or unreadable state file is treated as an empty set, never
// as "allow everything": every caller of loadNames rejects what it cannot
// find in the returned set.
func loadNames(path string) map[string]bool {
	names := map[string]bool{}
	data, err := os.ReadFile(path) //nolint:gosec // test-owned state file under t.TempDir()
	if err != nil {
		return names
	}
	var list []string
	if err := json.Unmarshal(data, &list); err != nil {
		return names
	}
	for _, n := range list {
		names[n] = true
	}
	return names
}

func writeNames(path string, names map[string]bool) {
	list := make([]string, 0, len(names))
	for n := range names {
		list = append(list, n)
	}
	data, err := json.Marshal(list)
	if err != nil {
		fmt.Fprintf(os.Stderr, "realagentwrapper: marshal state: %v\n", err)
		os.Exit(1)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "realagentwrapper: write state: %v\n", err)
		os.Exit(1)
	}
}

func recordName(path, name string) {
	names := loadNames(path)
	if names[name] {
		return
	}
	names[name] = true
	writeNames(path, names)
}

// forgetName removes name from the recorded set, called only after a "rm"
// of it has been forwarded successfully. Without this, a later "ls -q"
// would keep reporting the removed sandbox, and sbx.New's own sweep would
// try to remove it a second time and fail.
func forgetName(path, name string) {
	names := loadNames(path)
	if !names[name] {
		return
	}
	delete(names, name)
	writeNames(path, names)
}

func reject(reason string) {
	fmt.Fprintf(os.Stderr, "realagentwrapper: refused: %s\n", reason)
	os.Exit(1)
}

func flagValue(args []string, flag string) (string, bool) {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1], true
		}
	}
	return "", false
}

// realNames asks the real sbx for its own "ls -q", independent of this
// wrapper's recorded set, so "run" can refuse to claim a name that already
// exists on the real sbx but that this test never created.
func realNames() (map[string]bool, error) {
	cmd := exec.Command(realSbxPath(), "ls", "-q") //nolint:gosec // test-resolved real sbx path, fixed argv
	out, err := cmd.Output()
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for _, n := range strings.Fields(string(out)) {
		names[n] = true
	}
	return names, nil
}

func forward(args []string) {
	cmd := exec.Command(realSbxPath(), args...) //nolint:gosec // test-resolved real sbx path, validated argv
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = os.Environ()
	err := cmd.Run()
	if err == nil {
		return
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		os.Exit(exitErr.ExitCode())
	}
	fmt.Fprintf(os.Stderr, "realagentwrapper: forward: %v\n", err)
	os.Exit(1)
}

func main() {
	args := os.Args[1:]
	if len(args) == 0 {
		forward(args)
		return
	}
	state := statePath()
	switch args[0] {
	case "ls":
		if len(args) == 2 && args[1] == "-q" {
			for name := range loadNames(state) {
				fmt.Println(name)
			}
			return
		}
		reject("unsupported ls invocation")
	case "run":
		name, ok := flagValue(args, "--name")
		if !ok {
			reject("run without --name")
		}
		if loadNames(state)[name] {
			reject("run with a name this test has already recorded")
		}
		existing, err := realNames()
		if err != nil {
			reject("run: could not confirm the name is not already in use")
		}
		if existing[name] {
			reject("run with a name that already exists")
		}
		// Record before forwarding, so a create call that fails partway
		// still leaves the name cleanable by a later "rm --force".
		recordName(state, name)
		forward(args)
	case "rm":
		// Only the exact shape the executor and this test use: one name,
		// nothing else. "rm --force mine someone-elses" is rejected, not
		// silently allowed because the first name was recorded.
		if len(args) != 3 || args[1] != "--force" {
			reject(`rm: want exactly "rm --force <name>"`)
		}
		name := args[2]
		if !loadNames(state)[name] {
			reject("rm of a sandbox this test did not create")
		}
		forward(args)
		forgetName(state, name)
	case "policy":
		if len(args) != 6 || args[1] != "allow" || args[2] != "network" || args[4] != "--sandbox" {
			reject(`policy: want exactly "policy allow network <host> --sandbox <name>"`)
		}
		name := args[5]
		if !loadNames(state)[name] {
			reject("policy for a sandbox this test did not create")
		}
		forward(args)
	case "stop":
		if len(args) != 2 {
			reject(`stop: want exactly "stop <name>"`)
		}
		name := args[1]
		if !loadNames(state)[name] {
			reject("stop of a sandbox this test did not create")
		}
		forward(args)
	case "exec":
		// Resolve the sandbox name by skipping any flag (and its value)
		// placed before it, such as "-e CODEX_HOME=x": today's
		// args[1] == name breaks the moment a flag precedes the name.
		rest := args[1:]
		i := 0
		for i < len(rest) && strings.HasPrefix(rest[i], "-") {
			i += 2
		}
		if i >= len(rest) {
			reject("exec without a sandbox name")
		}
		name := rest[i]
		if !loadNames(state)[name] {
			reject("exec on a sandbox this test did not create")
		}
		for j, a := range rest[i+1:] {
			if a == "claude" || a == "codex" {
				probe := os.Getenv("REALSBX_PROBE_SCRIPT")
				if probe == "" {
					reject("agent launch with no probe script configured")
				}
				// Forward everything up to (not including) the matched
				// agent token, so flags before the name and any prefix
				// between the name and the agent (such as the "env -u"
				// that drops GH_TOKEN/GITHUB_TOKEN) survive into the
				// substituted probe call.
				forwardArgs := append([]string{"exec"}, rest[:i+1+j]...)
				forwardArgs = append(forwardArgs, "sh", "-c", probe)
				forward(forwardArgs)
				return
			}
		}
		forward(args)
	case "secret":
		// Forward only a read-only listing, for a sandbox this test
		// created or the global scope; every other secret subcommand
		// (set, set-custom, rm, ...) is refused, so a test that needs
		// one calls the real sbx binary directly instead.
		if len(args) == 5 && args[1] == "ls" && args[2] == "--sandbox" && args[4] == "--json" {
			name := args[3]
			if !loadNames(state)[name] {
				reject("secret ls --sandbox for a sandbox this test did not create")
			}
			forward(args)
			return
		}
		if len(args) == 4 && args[1] == "ls" && args[2] == "--global" && args[3] == "--json" {
			forward(args)
			return
		}
		reject(`secret: want exactly "secret ls --sandbox <name> --json" or "secret ls --global --json"`)
	case "settings":
		reject("settings command")
	default:
		reject("unrecognized command")
	}
}
