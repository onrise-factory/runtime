//go:build linux || darwin

package doctor

import (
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
// always the group id, with no Getpgid lookup needed. A lookup would
// be wrong here anyway: if cmd's own process has already exited and
// been reaped (its wrapper script can exit before a forked
// grandchild that is still holding the output pipe open does),
// Getpgid(pid) fails even though the group, identified by that same
// number, is still alive through the grandchild and still signalable.
func killProcessGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
