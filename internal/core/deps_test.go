package core

import (
	"os/exec"
	"strings"
	"testing"
)

func TestDeps_StdlibOnly(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go is not on PATH; skipping dependency-closure check")
	}

	const corePkg = "github.com/onrise-factory/runtime/internal/core"

	out, err := exec.Command(goBin, "list", "-deps", corePkg).CombinedOutput() //nolint:gosec // goBin is resolved by exec.LookPath, corePkg is a literal, never external input
	if err != nil {
		t.Fatalf("go list -deps %s failed: %v\n%s", corePkg, err, out)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if line == corePkg {
			continue
		}
		slashIdx := strings.Index(line, "/")
		var firstSegment string
		if slashIdx == -1 {
			firstSegment = line
		} else {
			firstSegment = line[:slashIdx]
		}
		if strings.Contains(firstSegment, ".") {
			t.Errorf("internal/core depends on non-stdlib package %q", line)
		}
	}
}
