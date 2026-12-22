package sbx

import (
	"context"
	"errors"
	"fmt"
	"time"
)

var ErrSSHAgentForwarded = errors.New("sbx ssh agent forwarding")

// SSHAgentError reports that the pre-start check inside the sandbox could
// not establish that no SSH agent is reachable. Unclear is true when the
// check itself failed to run or returned something other than a clear
// REACHABLE or NONE.
type SSHAgentError struct {
	Unclear bool
}

func (e *SSHAgentError) Error() string {
	if e.Unclear {
		return fmt.Sprintf("%s: the sandbox's SSH agent check did not return a clear answer; check ssh.agentSocketPath, the sbx version, and that socat and timeout are present in the sandbox image", ErrSSHAgentForwarded)
	}
	return fmt.Sprintf("%s: an SSH agent answered inside the sandbox; check the sbx setting ssh.agentSocketPath and the sbx version", ErrSSHAgentForwarded)
}
func (e *SSHAgentError) Unwrap() error        { return ErrSSHAgentForwarded }
func (e *SSHAgentError) Is(target error) bool { return target == ErrSSHAgentForwarded }
func (e *SSHAgentError) ExitCode() int        { return 2 }

// agentCheckScript probes, from inside the sandbox, every distinct
// candidate that could answer as an SSH agent: the Docker Sandboxes gateway
// port, /run/ssh-agent.sock if it is a socket, and $SSH_AUTH_SOCK if it is
// set, is a socket and differs from /run/ssh-agent.sock. It prints exactly
// one of NONE, REACHABLE or UNCLEAR: REACHABLE if any candidate replies,
// NONE only if every candidate that was probed finished cleanly with zero
// bytes, UNCLEAR otherwise. It sends the raw SSH agent wire request for
// SSH2_AGENTC_REQUEST_IDENTITIES and looks only at whether any reply bytes
// come back, because an agent with zero keys still answers, and a sealed
// port's exit code is otherwise indistinguishable from a broken probe.
const agentCheckScript = `set -u
have() { command -v "$1" >/dev/null 2>&1; }
if ! have socat || ! have timeout; then
  printf 'UNCLEAR\n'
  exit 0
fi
probe_one() {
  f="/tmp/.onrise-sshcheck-$$-$1"
  rm -f "$f"
  printf '\000\000\000\001\013' | timeout 5 socat -t 10 - "$2" >"$f" 2>/dev/null
  rc=$?
  if [ -s "$f" ]; then sz=nonzero; else sz=zero; fi
  rm -f "$f"
  printf '%s %s' "$rc" "$sz"
}

reachable=0
all_clean=1
check() {
  rc="$1"
  sz="$2"
  if [ "$sz" = nonzero ]; then reachable=1; fi
  if [ "$rc" != 0 ] || [ "$sz" != zero ]; then all_clean=0; fi
}

gw=$(probe_one gw TCP:gateway.docker.internal:3129)
check "${gw%% *}" "${gw##* }"

sock_a=""
if [ -S /run/ssh-agent.sock ]; then
  sock_a=/run/ssh-agent.sock
  a=$(probe_one sock_a UNIX-CONNECT:"$sock_a")
  check "${a%% *}" "${a##* }"
fi

if [ -n "${SSH_AUTH_SOCK:-}" ] && [ -S "$SSH_AUTH_SOCK" ] && [ "$SSH_AUTH_SOCK" != "$sock_a" ]; then
  b=$(probe_one sock_b UNIX-CONNECT:"$SSH_AUTH_SOCK")
  check "${b%% *}" "${b##* }"
fi

if [ "$reachable" -eq 1 ]; then
  printf 'REACHABLE\n'
elif [ "$all_clean" -eq 1 ]; then
  printf 'NONE\n'
else
  printf 'UNCLEAR\n'
fi
`

// checkNoAgent runs agentCheckScript inside the named sandbox and treats
// NONE, REACHABLE and anything else (an exec error included) as the only
// three possible outcomes. It never includes the check's own output in the
// returned error.
func (e *Executor) checkNoAgent(ctx context.Context, name string) error {
	checkCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := e.commandOutput(checkCtx, "exec", name, "sh", "-c", agentCheckScript)
	if err != nil {
		return &SSHAgentError{Unclear: true}
	}
	switch out {
	case "NONE":
		return nil
	case "REACHABLE":
		return &SSHAgentError{Unclear: false}
	default:
		return &SSHAgentError{Unclear: true}
	}
}
