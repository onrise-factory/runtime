package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestDemoOutput(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(t.TempDir(), "dsse-demo")
	build := exec.Command("go", "build", "-o", binary, ".") //nolint:gosec // fixed test command and temporary output path
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}
	cmd := exec.Command(binary, "--out-dir", dir) //nolint:gosec // executes the binary built in a test directory
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("demo: %v: %s", err, out)
	}
	want := "valid: accepted\npayload-byte: rejected\nsignature: rejected\nwrong-key: rejected\n"
	if string(out) != want {
		t.Fatalf("output = %q", out)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].Name() != "envelope.json" || entries[1].Name() != "public-key.hex" {
		t.Fatal(entries)
	}
	verifyArgs := []string{"--verify", "--envelope", filepath.Join(dir, "envelope.json"), "--public-key", filepath.Join(dir, "public-key.hex")}
	verify := exec.Command(binary, verifyArgs...) //nolint:gosec // executes the binary built in a test directory
	out, err = verify.CombinedOutput()
	if err != nil || string(out) != "valid: accepted\n" {
		t.Fatalf("verify: %v: %q", err, out)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "public-key.hex")) //nolint:gosec // reads a file exported to t.TempDir
	if data[0] == '0' {
		data[0] = '1'
	} else {
		data[0] = '0'
	}
	_ = os.WriteFile(filepath.Join(dir, "public-key.hex"), data, 0600) //nolint:gosec // changes a file exported to t.TempDir
	tampered := exec.Command(binary, verifyArgs...)                    //nolint:gosec // executes the binary built in a test directory
	out, err = tampered.CombinedOutput()
	if err == nil || string(out) != "valid: rejected\n" {
		t.Fatalf("tamper: %v: %q", err, out)
	}
}
