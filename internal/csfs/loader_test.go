package csfs

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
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

func TestLoad_ScenariosDirInRepo_RejectedPointingAtOnriseHome(t *testing.T) {
	dir := filepath.Join("testdata", "scenarios-in-repo")

	_, errs, unsupported, err := Load(dir, t.TempDir())
	if err != nil {
		t.Fatalf("Load: unexpected error %v", err)
	}
	if len(errs) != 0 {
		t.Fatalf("Load errs = %v, want empty", errs)
	}
	if len(unsupported) != 1 {
		t.Fatalf("Load unsupported = %v, want exactly one entry", unsupported)
	}

	got := unsupported[0]
	if got.File != "scenarios" {
		t.Errorf("unsupported[0].File = %q, want %q", got.File, "scenarios")
	}
	wantSubstr := "ONRISE_HOME/scenarios/scenarios-in-repo-factory/"
	if !strings.Contains(got.Field, wantSubstr) {
		t.Errorf("unsupported[0].Field = %q, want it to contain %q", got.Field, wantSubstr)
	}
}

func TestLoad_HoldoutSuiteMissing_RejectedBeforeAnyStageRuns(t *testing.T) {
	dir := filepath.Join("testdata", "holdout-missing-suite")

	factory, errs, unsupported, err := Load(dir, t.TempDir())
	if err != nil {
		t.Fatalf("Load: unexpected error %v", err)
	}
	if len(errs) != 0 {
		t.Fatalf("Load errs = %v, want empty", errs)
	}
	if len(unsupported) != 1 {
		t.Fatalf("Load unsupported = %v, want exactly one entry", unsupported)
	}
	if !reflect.DeepEqual(factory, Factory{}) {
		t.Errorf("Load factory = %+v, want zero value: no stage should run when the holdout suite is missing", factory)
	}

	got := unsupported[0]
	if got.File != "software-factory.yaml" {
		t.Errorf("unsupported[0].File = %q, want %q", got.File, "software-factory.yaml")
	}
	want := `stages/work/holdout/suite: holdout suite "nope" not found in ONRISE_HOME/scenarios/holdout-missing-suite-factory/`
	if got.Field != want {
		t.Errorf("unsupported[0].Field = %q, want %q", got.Field, want)
	}
}

func TestLoad_HoldoutCaseWithoutCommand_Rejected(t *testing.T) {
	dir := filepath.Join("testdata", "holdout-cases-without-command")
	onriseHome := t.TempDir()

	suiteDir := filepath.Join(onriseHome, "scenarios", "holdout-cases-without-command-factory", "eval")
	writeFile(t, filepath.Join(suiteDir, "suite.yaml"), "name: eval\nminSatisfaction: 0.8\ncases: [good, bad]\n")
	writeFile(t, filepath.Join(suiteDir, "cases", "good.yaml"),
		"title: Good case\nacceptance: It works.\ncommand: make test\n")
	writeFile(t, filepath.Join(suiteDir, "cases", "bad.yaml"),
		"title: Bad case\nacceptance: It works.\n")

	factory, errs, unsupported, err := Load(dir, onriseHome)
	if err != nil {
		t.Fatalf("Load: unexpected error %v", err)
	}
	if len(errs) != 0 {
		t.Fatalf("Load errs = %v, want empty", errs)
	}
	if len(unsupported) != 1 {
		t.Fatalf("Load unsupported = %v, want exactly one entry", unsupported)
	}
	if !reflect.DeepEqual(factory, Factory{}) {
		t.Errorf("Load factory = %+v, want zero value", factory)
	}

	got := unsupported[0]
	if got.File != "software-factory.yaml" {
		t.Errorf("unsupported[0].File = %q, want %q", got.File, "software-factory.yaml")
	}
	want := "scenarios/eval/cases/bad/command"
	if got.Field != want {
		t.Errorf("unsupported[0].Field = %q, want %q", got.Field, want)
	}
}

func TestLoad_HoldoutSuiteSymlink_RejectedAsMissing(t *testing.T) {
	dir := filepath.Join("testdata", "holdout-cases-without-command")
	onriseHome := t.TempDir()

	elsewhere := filepath.Join(onriseHome, "elsewhere.yaml")
	writeFile(t, elsewhere, "name: eval\nminSatisfaction: 0.8\ncases: [good]\n")

	suiteDir := filepath.Join(onriseHome, "scenarios", "holdout-cases-without-command-factory", "eval")
	if err := os.MkdirAll(suiteDir, 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(suiteDir, "suite.yaml")); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	_, errs, unsupported, err := Load(dir, onriseHome)
	if err != nil {
		t.Fatalf("Load: unexpected error %v", err)
	}
	if len(errs) != 0 {
		t.Fatalf("Load errs = %v, want empty", errs)
	}
	if len(unsupported) != 1 {
		t.Fatalf("Load unsupported = %v, want exactly one entry", unsupported)
	}

	got := unsupported[0]
	want := `stages/work/holdout/suite: holdout suite "eval" not found in ONRISE_HOME/scenarios/holdout-cases-without-command-factory/`
	if got.Field != want {
		t.Errorf("unsupported[0].Field = %q, want %q: a symlinked suite.yaml must not be read as a regular file", got.Field, want)
	}
}
