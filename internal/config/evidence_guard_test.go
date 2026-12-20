package config

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// configPkg is this package's own import path: the package TokenStore
// and Token() live in. The per-install token's raw value must never
// reach an evidence-producing package, and the forward-looking way to
// check that (no evidence-writer exists yet to exercise directly) is
// to assert neither evidence-producing package's import closure ever
// gains this package.
const configPkg = "github.com/onrise-factory/runtime/internal/config" //nolint:gosec // an import path, not a credential; gosec's G101 heuristic misfires on the nearby doc comment's use of the word "token"

// evidenceProducingPackages are today's two evidence-producing
// packages: internal/core defines the evidence types, internal/ledger
// writes evidence records to disk.
var evidenceProducingPackages = []string{
	"github.com/onrise-factory/runtime/internal/core",
	"github.com/onrise-factory/runtime/internal/ledger",
}

// TestEvidencePackages_DoNotImportTokenAPI uses the same `go list
// -deps` mechanism internal/core/deps_test.go and
// internal/engine/deps_test.go already use for other import-direction
// guards in this repo, applied here in the direction this task needs:
// neither evidence-producing package's import closure may ever gain
// tokenAPIPkg. A future change that genuinely needs internal/config in
// one of those packages for an unrelated reason would fail this test
// and need a deliberate, reviewed change — the point of the guard,
// not a gap in it.
func TestEvidencePackages_DoNotImportTokenAPI(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go is not on PATH; skipping dependency-closure check")
	}

	for _, pkg := range evidenceProducingPackages {
		t.Run(pkg, func(t *testing.T) {
			cmd := exec.Command(goBin, "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", pkg) //nolint:gosec // goBin is resolved by exec.LookPath, pkg and the format string are literals, never external input
			cmd.Env = append(os.Environ(), "GOFLAGS=", "GOPROXY=off")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("go list -deps %s failed: %v\n%s", pkg, err, out)
			}

			for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
				line = strings.TrimSpace(line)
				if line == "" || line == pkg {
					continue
				}
				if line == configPkg {
					t.Errorf("%s depends on %s (the per-install token API); the token must never reach an evidence-producing package", pkg, configPkg)
				}
			}
		})
	}
}
