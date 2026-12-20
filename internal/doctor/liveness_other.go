//go:build !linux && !darwin

package doctor

// isProcessAlive always reports checked=false here: internal/procs
// only supports linux and darwin, and importing it on any other
// platform would fail to build (it shells out to platform-specific
// syscalls with no portable fallback of its own). checkServer turns
// checked=false into an honest WARN rather than guessing.
func isProcessAlive(int) (alive bool, checked bool) {
	return false, false
}
