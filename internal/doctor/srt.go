package doctor

import (
	"context"
	"os/exec"
	"runtime"
)

// checkSRT reports whether srt is installed and, if so, whether its
// extra dependencies (node, and bwrap on Linux) are present. srt is
// optional, so this never returns FAIL.
func checkSRT(ctx context.Context) Check {
	version, err := runVersion(ctx, "srt", "--version")
	if err != nil {
		return Check{"srt", WARN, "srt not installed (optional); install it to enable sandboxed runs"}
	}
	if _, err := exec.LookPath("node"); err != nil {
		return Check{"srt", WARN, "srt installed but node is missing; fix: install Node.js"}
	}
	if runtime.GOOS == "linux" {
		if _, err := exec.LookPath("bwrap"); err != nil {
			return Check{"srt", WARN, "srt installed but bwrap is missing; fix: install bubblewrap"}
		}
	}
	return Check{"srt", OK, sanitizeVersionOutput(version)}
}
