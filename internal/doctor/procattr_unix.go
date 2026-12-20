//go:build linux || darwin

package doctor

import (
	"os"
	"os/exec"
	"syscall"
)

// setProcessGroup starts cmd in its own process group, so
// killProcessGroup can later terminate it and every child it spawned
// (e.g. a wrapper script's forked subprocess) with one signal.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// killProcessGroup sends SIGKILL to cmd's whole process group, so a
// timeout ends a forked child (e.g. a shell script's own `sleep`) as
// well as cmd's own process. setProcessGroup starts cmd with Setpgid
// true and Pgid left at its zero value, which setpgid(2) defines as
// making cmd's own pid its process group id too — so that pid is
// always the group id, with no Getpgid lookup needed. This is cmd.Cancel
// itself, so it can race os/exec's own reap of the leader: a
// zero-signal probe first confirms the leader (and so the group, which
// this same pid also names) has not already been reaped and its pgid
// possibly reused, matching the os/exec convention of returning
// os.ErrProcessDone rather than signaling anything in that case.
func killProcessGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	if err := cmd.Process.Signal(syscall.Signal(0)); err != nil {
		if err == os.ErrProcessDone { //nolint:errorlint // os/exec itself defines and checks this sentinel by ==, never wrapped
			return os.ErrProcessDone
		}
	}
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
