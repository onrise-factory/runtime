package main

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// TestEvidenceFixture_WritesAVerifiableEnvelope builds this fixture
// generator and the already-existing dsse-demo binary, runs the
// generator, then runs dsse-demo --verify against its output — the
// same assertion the new CI step makes — proving it locally first so
// the CI change is not the first place it is exercised.
func TestEvidenceFixture_WritesAVerifiableEnvelope(t *testing.T) {
	root := t.TempDir()
	fixtureBin := filepath.Join(root, "evidence-fixture")
	demoBin := filepath.Join(root, "dsse-demo")

	if out, err := exec.Command("go", "build", "-o", fixtureBin, ".").CombinedOutput(); err != nil { //nolint:gosec // test-only: fixed args and a t.TempDir() output path
		t.Fatalf("build evidence-fixture: %v\n%s", err, out)
	}
	if out, err := exec.Command("go", "build", "-o", demoBin, "../dsse-demo").CombinedOutput(); err != nil { //nolint:gosec // test-only: fixed args and a t.TempDir() output path
		t.Fatalf("build dsse-demo: %v\n%s", err, out)
	}

	outDir := t.TempDir()
	if out, err := exec.Command(fixtureBin, "--out-dir", outDir).CombinedOutput(); err != nil { //nolint:gosec // fixtureBin is this test's own freshly built binary
		t.Fatalf("run evidence-fixture: %v\n%s", err, out)
	}

	verifyCmd := exec.Command(demoBin, "--verify", //nolint:gosec // demoBin is this test's own freshly built binary
		"--envelope", filepath.Join(outDir, "envelope.json"),
		"--public-key", filepath.Join(outDir, "public-key.hex"))
	out, err := verifyCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("dsse-demo --verify failed: %v\n%s", err, out)
	}
	if got := string(out); got != "valid: accepted\n" {
		t.Errorf("dsse-demo --verify output = %q, want %q", got, "valid: accepted\n")
	}
}
