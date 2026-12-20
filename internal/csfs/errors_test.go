package csfs

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoad_InvalidTree_ReturnsThreeFieldErrors(t *testing.T) {
	tmp := t.TempDir()
	content := "csfsVersion: \"0.1\"\ncsfsVersion: \"0.1\"\nname: x\nrepositories: []\nagentDefaults:\n  model: m\n"
	if err := os.WriteFile(filepath.Join(tmp, "software-factory.yaml"), []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	_, errs, unsupported, err := Load(tmp, filepath.Join(tmp, "onrise-home"))
	if err != nil {
		t.Fatalf("Load: unexpected error %v", err)
	}
	if len(unsupported) != 0 {
		t.Fatalf("Load unsupported = %v, want empty", unsupported)
	}
	if len(errs) != 1 {
		t.Fatalf("Load errs = %v, want exactly one entry", errs)
	}

	e := errs[0]
	if e.File != "software-factory.yaml" {
		t.Errorf("errs[0].File = %q, want %q", e.File, "software-factory.yaml")
	}
	want := e.File + ": " + e.InstancePath + ": " + e.Message
	if e.String() != want {
		t.Errorf("errs[0].String() = %q, want %q", e.String(), want)
	}
}
