package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestAtomicWriteFile_WritesNewFileAtExactPerm(t *testing.T) {
	dir := t.TempDir()
	data := []byte("hello")

	if err := atomicWriteFile(dir, "config.yaml", data, 0o600, nil); err != nil {
		t.Fatalf("atomicWriteFile: %v", err)
	}

	path := filepath.Join(dir, "config.yaml")
	got, err := os.ReadFile(path) //nolint:gosec // test-only: path built from t.TempDir(), no attacker-controlled input
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != string(data) {
		t.Errorf("content = %q, want %q", got, data)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("perm = %o, want %o", perm, 0o600)
	}
}

func TestAtomicWriteFile_OverwritesExistingAtomically(t *testing.T) {
	dir := t.TempDir()
	name := "config.yaml"

	if err := atomicWriteFile(dir, name, []byte("first"), 0o600, nil); err != nil {
		t.Fatalf("atomicWriteFile (first): %v", err)
	}
	if err := atomicWriteFile(dir, name, []byte("second-content"), 0o600, nil); err != nil {
		t.Fatalf("atomicWriteFile (second): %v", err)
	}

	got, err := os.ReadFile(filepath.Join(dir, name)) //nolint:gosec // test-only: path built from t.TempDir(), no attacker-controlled input
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(got) != "second-content" {
		t.Errorf("content = %q, want %q", got, "second-content")
	}
}

func TestAtomicWriteFile_BeforeRenameHookErrorLeavesPreviousFileIntact(t *testing.T) {
	dir := t.TempDir()
	name := "config.yaml"

	if err := atomicWriteFile(dir, name, []byte("original"), 0o600, nil); err != nil {
		t.Fatalf("atomicWriteFile (seed): %v", err)
	}

	hookErr := errors.New("injected failure")
	err := atomicWriteFile(dir, name, []byte("replacement"), 0o600, func() error { return hookErr })
	if !errors.Is(err, hookErr) {
		t.Fatalf("atomicWriteFile error = %v, want wrapping %v", err, hookErr)
	}

	entries, rerr := os.ReadDir(dir)
	if rerr != nil {
		t.Fatalf("ReadDir: %v", rerr)
	}
	if len(entries) != 1 {
		t.Errorf("dir entries = %v, want exactly [%s]", entries, name)
	}

	got, rferr := os.ReadFile(filepath.Join(dir, name)) //nolint:gosec // test-only: path built from t.TempDir(), no attacker-controlled input
	if rferr != nil {
		t.Fatalf("ReadFile: %v", rferr)
	}
	if string(got) != "original" {
		t.Errorf("content = %q, want %q (unchanged)", got, "original")
	}
}
