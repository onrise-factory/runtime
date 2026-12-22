package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// envSummary is the only environment information fakesbx ever logs: not
// the raw environment (which could include any token or key in the
// developer's or CI's environment), just whether SSH_AUTH_SOCK is present
// and whether this test's own marker variable has its expected value.
type envSummary struct {
	SSHAuthSockPresent bool `json:"ssh_auth_sock_present"`
	MarkerPresent      bool `json:"marker_present"`
}

func main() {
	f, err := os.OpenFile(os.Getenv("FAKE_SBX_LOG"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		os.Exit(3)
	}
	b, _ := json.Marshal(os.Args[1:])
	_, _ = f.Write(append(b, '\n'))
	_ = f.Close()
	if envLog := os.Getenv("FAKE_SBX_ENV_LOG"); envLog != "" {
		var summary envSummary
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "SSH_AUTH_SOCK=") {
				summary.SSHAuthSockPresent = true
			}
			if kv == "ONRISE_TEST_MARKER=present" {
				summary.MarkerPresent = true
			}
		}
		ef, err := os.OpenFile(envLog, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			os.Exit(3)
		}
		eb, _ := json.Marshal(summary)
		_, _ = ef.Write(append(eb, '\n'))
		_ = ef.Close()
	}
	if len(os.Args) == 1 {
		return
	}
	if os.Getenv("FAKE_SBX_HYPERVISOR") == "1" {
		_, _ = os.Stderr.Write([]byte("hypervisor unavailable\n"))
		os.Exit(1)
	}
	switch os.Args[1] {
	case "run":
		if len(os.Args) > 3 {
			_ = os.WriteFile(filepath.Join(os.Args[3], "written-by-guest"), []byte("ok"), 0o600)
		}
	case "exec":
		// Resolve the sandbox name by skipping any flag (and its value)
		// placed before it, the way the real sbx does: "-e CODEX_HOME=x"
		// is consumed here, generically, as "a flag token starting with
		// '-' plus the value token after it."
		rest := os.Args[2:]
		i := 0
		for i < len(rest) && strings.HasPrefix(rest[i], "-") {
			i += 2
		}
		if i >= len(rest) {
			os.Exit(127)
		}
		cmdArgs := rest[i+1:]
		// The real sbx takes the first token after the name as the
		// command to run. A flag there (such as "-e" placed after the
		// name instead of before it) is not a valid command and exits
		// 127, the way "executable file \"-e\" not found" does for real.
		if len(cmdArgs) == 0 || strings.HasPrefix(cmdArgs[0], "-") {
			os.Exit(127)
		}
		if cmdArgs[0] == "sh" {
			switch os.Getenv("FAKE_SBX_SSH_CHECK") {
			case "reachable":
				_, _ = os.Stdout.Write([]byte("REACHABLE\n"))
			case "unclear":
				_, _ = os.Stdout.Write([]byte("garbage\n"))
			case "fail":
				_, _ = os.Stdout.Write([]byte("/tmp/fake-socket-path\n"))
				_, _ = os.Stderr.Write([]byte("/tmp/fake-socket-path\n"))
				os.Exit(1)
			case "hang":
				time.Sleep(30 * time.Second)
			default:
				_, _ = os.Stdout.Write([]byte("NONE\n"))
			}
			return
		}
		if os.Getenv("FAKE_SBX_HANG") == "1" {
			time.Sleep(30 * time.Second)
		}
		if os.Getenv("FAKE_SBX_STREAM") == "1" {
			_, _ = os.Stdout.Write([]byte("{\"type\":\"message\"}\n"))
			time.Sleep(2 * time.Second)
		}
	case "ls":
		_, _ = os.Stdout.Write([]byte(os.Getenv("FAKE_SBX_NAMES")))
	case "policy":
		if os.Getenv("FAKE_SBX_DENY") == "1" {
			_, _ = os.Stderr.Write([]byte("HTTP 403 Approval required: api.anthropic.com\n"))
			os.Exit(1)
		}
	}
}
