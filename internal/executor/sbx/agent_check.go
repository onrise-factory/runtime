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

// agentCheckScript probes, from inside the sandbox, whether an SSH agent
// answers either through the usual socket or through a direct connection to
// the Docker Sandboxes gateway port, and prints exactly one of NONE,
// REACHABLE or UNCLEAR. It sends the raw SSH agent wire request for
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
gw=$(probe_one gw TCP:gateway.docker.internal:3129)
gw_rc=${gw%% *}
gw_sz=${gw##* }
usual_applicable=0
usual_rc=1
usual_sz=zero
if [ -S /run/ssh-agent.sock ]; then
  usual_applicable=1
  u=$(probe_one usual UNIX-CONNECT:/run/ssh-agent.sock)
elif [ -n "${SSH_AUTH_SOCK:-}" ] && [ -S "$SSH_AUTH_SOCK" ]; then
  usual_applicable=1
  u=$(probe_one usual UNIX-CONNECT:"$SSH_AUTH_SOCK")
fi
if [ "$usual_applicable" -eq 1 ]; then
  usual_rc=${u%% *}
  usual_sz=${u##* }
fi
if [ "$gw_sz" = nonzero ]; then
  printf 'REACHABLE\n'; exit 0
fi
if [ "$usual_applicable" -eq 1 ] && [ "$usual_sz" = nonzero ]; then
  printf 'REACHABLE\n'; exit 0
fi
gw_clean=0
[ "$gw_rc" = 0 ] && [ "$gw_sz" = zero ] && gw_clean=1
usual_clean=1
if [ "$usual_applicable" -eq 1 ]; then
  usual_clean=0
  [ "$usual_rc" = 0 ] && [ "$usual_sz" = zero ] && usual_clean=1
fi
if [ "$gw_clean" -eq 1 ] && [ "$usual_clean" -eq 1 ]; then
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
