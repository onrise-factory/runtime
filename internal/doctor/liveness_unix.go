//go:build linux || darwin

package doctor

import "github.com/onrise-factory/runtime/internal/procs"

// isProcessAlive reports whether pid is a live, non-zombie process,
// using internal/procs' own zombie-aware check. checked is always
// true here: linux and darwin are the two platforms internal/procs
// supports. See liveness_other.go for every other platform, where
// internal/procs cannot be imported at all without widening its own
// platform support.
func isProcessAlive(pid int) (alive bool, checked bool) {
	return procs.IsAlive(pid), true
}
