package core

import (
	"os"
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

	cmd := exec.Command(goBin, "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", corePkg) //nolint:gosec // goBin is resolved by exec.LookPath, corePkg and the format string are literals, never external input
	cmd.Env = append(os.Environ(), "GOFLAGS=", "GOPROXY=off")
	out, err := cmd.CombinedOutput()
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
		t.Errorf("internal/core depends on non-standard-library package %q", line)
	}
}
