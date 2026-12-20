//go:build !linux && !darwin

package doctor

import "os/exec"

// setProcessGroup is a no-op on platforms without POSIX process
// groups: a timeout still ends cmd's own process, just not a child it
// may have forked. Out of scope here (D12): Windows is not a
// supported platform, but the package must still compile on it.
func setProcessGroup(*exec.Cmd) {}

// killProcessGroup falls back to killing just cmd's own process: this
// platform has no process-group tree-kill. A timeout still stays
// bounded here (prepareCmd's cmd.WaitDelay forces Wait to give up on
// the pipes on time regardless), but killing a grandchild cmd forked
// rather than exec'd into is best-effort and not guaranteed on this
// platform, unlike on Unix.
func killProcessGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
