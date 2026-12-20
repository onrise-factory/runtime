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
// well as cmd's own process. It falls back to killing just cmd's
// process if the group cannot be resolved.
func killProcessGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	pgid, err := syscall.Getpgid(cmd.Process.Pid)
	if err != nil {
		return cmd.Process.Kill()
	}
	return syscall.Kill(-pgid, syscall.SIGKILL)
}
