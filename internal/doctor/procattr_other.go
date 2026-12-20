//go:build !linux && !darwin

package doctor

import "os/exec"

// setProcessGroup is a no-op on platforms without POSIX process
// groups: a timeout still ends cmd's own process, just not a child it
// may have forked. Out of scope here (D12): Windows is not a
// supported platform, but the package must still compile on it.
func setProcessGroup(*exec.Cmd) {}

// killProcessGroup falls back to killing just cmd's own process: a
// grandchild it forked (rather than exec'd into) can survive and keep
// holding the output pipe open past that. prepareCmd's cmd.WaitDelay
// still bounds how long Wait or CombinedOutput can block on that,
// since it forces them to give up on the pipes a fixed time after
// Cancel runs even if closing them never actually happens — so a
// check still returns on time on this platform, just without the
// guarantee the surviving grandchild is gone afterward.
func killProcessGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
