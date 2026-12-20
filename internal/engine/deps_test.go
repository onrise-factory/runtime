package engine_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// moduleRoot returns the directory containing go.mod, so `go list`
// patterns like ./cmd/... resolve the same way regardless of go test's
// own working directory.
func moduleRoot(t *testing.T, goBin string) string {
	t.Helper()
	cmd := exec.Command(goBin, "env", "GOMOD") //nolint:gosec // goBin is resolved by exec.LookPath
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go env GOMOD: %v", err)
	}
	return filepath.Dir(strings.TrimSpace(string(out)))
}

const (
	enginePkg   = "github.com/onrise-factory/runtime/internal/engine"
	dbosPkg     = "github.com/dbos-inc/dbos-transact-golang"
	spikePrefix = "github.com/onrise-factory/runtime/spike"
)

// goListPackages runs `go list` over pattern and returns one ImportPath
// per line.
func goListPackages(t *testing.T, goBin, root string, pattern ...string) []string {
	t.Helper()
	args := append([]string{"list"}, pattern...)
	cmd := exec.Command(goBin, args...) //nolint:gosec // goBin is resolved by exec.LookPath, pattern is a literal, never external input
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOFLAGS=", "GOPROXY=off")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list %v failed: %v\n%s", pattern, err, out)
	}
	var pkgs []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			pkgs = append(pkgs, line)
		}
	}
	return pkgs
}

// goListDeps returns pkg's non-standard-library import closure, one
// ImportPath per line, the same invocation internal/core/deps_test.go
// already uses.
func goListDeps(t *testing.T, goBin, root, pkg string) []string {
	t.Helper()
	cmd := exec.Command(goBin, "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", pkg) //nolint:gosec // goBin is resolved by exec.LookPath, pkg comes from go list itself, never external input
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "GOFLAGS=", "GOPROXY=off")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps %s failed: %v\n%s", pkg, err, out)
	}
	var deps []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			deps = append(deps, line)
		}
	}
	return deps
}

func hasDep(deps []string, pkg string) bool {
	for _, d := range deps {
		if d == pkg {
			return true
		}
	}
	return false
}

func hasDepWithPrefix(deps []string, prefix string) (string, bool) {
	for _, d := range deps {
		if d == prefix || strings.HasPrefix(d, prefix+"/") {
			return d, true
		}
	}
	return "", false
}

// TestDeps_NoEngineOrSpikeImportOutsideEngine proves AC8's two rules
// (design.md's orchestrator revision #1): (a) no non-test package under
// cmd/ or internal/, except exactly internal/engine, has
// dbos-transact-golang anywhere in its import closure; (b) no non-test
// package under cmd/ or internal/, internal/engine included, has
// spike/ anywhere in its import closure.
func TestDeps_NoEngineOrSpikeImportOutsideEngine(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go is not on PATH; skipping dependency-closure check")
	}

	root := moduleRoot(t, goBin)
	pkgs := goListPackages(t, goBin, root, "./cmd/...", "./internal/...")
	if len(pkgs) == 0 {
		t.Fatal("go list ./cmd/... ./internal/... returned no packages")
	}

	for _, pkg := range pkgs {
		deps := goListDeps(t, goBin, root, pkg)

		if pkg != enginePkg {
			if hasDep(deps, dbosPkg) {
				t.Errorf("package %q (not internal/engine) imports %s", pkg, dbosPkg)
			}
		}

		if hit, found := hasDepWithPrefix(deps, spikePrefix); found {
			t.Errorf("package %q imports %s", pkg, hit)
		}
	}
}

// TestDeps_SelfTestCatchesPlantedDBOSImport proves the DBOS check in
// TestDeps_NoEngineOrSpikeImportOutsideEngine would actually catch a
// violation: internal/core, deliberately not exempted, is asserted not
// to depend on dbos-transact-golang today — if this ever starts
// failing because internal/core legitimately needs that dependency, the
// exemption list above needs revisiting, not this test deleting.
func TestDeps_SelfTestCatchesPlantedDBOSImport(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go is not on PATH; skipping dependency-closure check")
	}
	const corePkg = "github.com/onrise-factory/runtime/internal/core"
	deps := goListDeps(t, goBin, moduleRoot(t, goBin), corePkg)
	if hasDep(deps, dbosPkg) {
		t.Fatalf("internal/core unexpectedly depends on %s; the AC8 check's exemption list needs revisiting", dbosPkg)
	}
}
