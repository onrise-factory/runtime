package csfs

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFindRoot_WalksUpToSoftwareFactoryYAML(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "a")
	leaf := filepath.Join(root, "b", "c")
	if err := os.MkdirAll(leaf, 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "software-factory.yaml"), []byte("csfsVersion: \"0.1\"\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	got, err := FindRoot(leaf)
	if err != nil {
		t.Fatalf("FindRoot: %v", err)
	}

	wantRoot, err := filepath.Abs(root)
	if err != nil {
		t.Fatalf("filepath.Abs: %v", err)
	}
	if got != wantRoot {
		t.Errorf("FindRoot(%q) = %q, want %q", leaf, got, wantRoot)
	}
}

func TestFindRoot_NoRootReturnsRootNotFoundError(t *testing.T) {
	tmp := t.TempDir()

	_, err := FindRoot(tmp)

	var notFound *RootNotFoundError
	if err == nil {
		t.Fatalf("FindRoot: want error, got nil")
	}
	ok := false
	if nf, is := err.(*RootNotFoundError); is {
		ok = true
		notFound = nf
	}
	if !ok {
		t.Fatalf("FindRoot error = %T, want *RootNotFoundError", err)
	}
	if notFound.Path != tmp {
		t.Errorf("RootNotFoundError.Path = %q, want %q", notFound.Path, tmp)
	}
	want := "no software-factory.yaml at " + tmp
	if err.Error() != want {
		t.Errorf("Error() = %q, want %q", err.Error(), want)
	}
}
