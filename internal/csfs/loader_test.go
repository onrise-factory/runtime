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

const wantMissingEvalSuite = `stages/work/holdout/suite: holdout suite "eval" not found in ONRISE_HOME/scenarios/holdout-cases-without-command-factory/`

func TestLoad_HoldoutSymlinkedFactoryDir_RejectedAsMissing(t *testing.T) {
	dir := filepath.Join("testdata", "holdout-cases-without-command")
	onriseHome := t.TempDir()

	elsewhere := filepath.Join(onriseHome, "elsewhere")
	writeFile(t, filepath.Join(elsewhere, "eval", "suite.yaml"), "name: eval\nminSatisfaction: 0.8\ncases: [good]\n")
	writeFile(t, filepath.Join(elsewhere, "eval", "cases", "good.yaml"),
		"title: Good case\nacceptance: It works.\ncommand: make test\n")

	if err := os.MkdirAll(filepath.Join(onriseHome, "scenarios"), 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(onriseHome, "scenarios", "holdout-cases-without-command-factory")); err != nil {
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
	if got := unsupported[0].Field; got != wantMissingEvalSuite {
		t.Errorf("unsupported[0].Field = %q, want %q: a symlinked factory directory must not be followed outside ONRISE_HOME/scenarios", got, wantMissingEvalSuite)
	}
}

func TestLoad_HoldoutSymlinkedSuiteDir_RejectedAsMissing(t *testing.T) {
	dir := filepath.Join("testdata", "holdout-cases-without-command")
	onriseHome := t.TempDir()

	elsewhere := filepath.Join(onriseHome, "elsewhere-eval")
	writeFile(t, filepath.Join(elsewhere, "suite.yaml"), "name: eval\nminSatisfaction: 0.8\ncases: [good]\n")
	writeFile(t, filepath.Join(elsewhere, "cases", "good.yaml"),
		"title: Good case\nacceptance: It works.\ncommand: make test\n")

	factoryDir := filepath.Join(onriseHome, "scenarios", "holdout-cases-without-command-factory")
	if err := os.MkdirAll(factoryDir, 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.Symlink(elsewhere, filepath.Join(factoryDir, "eval")); err != nil {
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
	if got := unsupported[0].Field; got != wantMissingEvalSuite {
		t.Errorf("unsupported[0].Field = %q, want %q: a symlinked suite directory must not be followed outside ONRISE_HOME/scenarios", got, wantMissingEvalSuite)
	}
}

func TestLoad_HoldoutSymlinkedCasesDir_RejectedAsMissingCommand(t *testing.T) {
	dir := filepath.Join("testdata", "holdout-cases-without-command")
	onriseHome := t.TempDir()

	suiteDir := filepath.Join(onriseHome, "scenarios", "holdout-cases-without-command-factory", "eval")
	writeFile(t, filepath.Join(suiteDir, "suite.yaml"), "name: eval\nminSatisfaction: 0.8\ncases: [good]\n")

	elsewhereCases := filepath.Join(onriseHome, "elsewhere-cases")
	writeFile(t, filepath.Join(elsewhereCases, "good.yaml"), "title: Good case\nacceptance: It works.\ncommand: make test\n")
	if err := os.Symlink(elsewhereCases, filepath.Join(suiteDir, "cases")); err != nil {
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
	if got.File != "software-factory.yaml" {
		t.Errorf("unsupported[0].File = %q, want %q", got.File, "software-factory.yaml")
	}
	want := "scenarios/eval/cases/good/command"
	if got.Field != want {
		t.Errorf("unsupported[0].Field = %q, want %q: a symlinked cases directory must not be followed outside ONRISE_HOME/scenarios", got.Field, want)
	}
}

func TestLoad_HoldoutSuiteWithEmptyCasesList_RejectedAsMissing(t *testing.T) {
	dir := filepath.Join("testdata", "holdout-cases-without-command")
	onriseHome := t.TempDir()

	suiteDir := filepath.Join(onriseHome, "scenarios", "holdout-cases-without-command-factory", "eval")
	writeFile(t, filepath.Join(suiteDir, "suite.yaml"), "name: eval\nminSatisfaction: 0.8\ncases: []\n")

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
	if got := unsupported[0].Field; got != wantMissingEvalSuite {
		t.Errorf("unsupported[0].Field = %q, want %q: an empty cases list makes the suite as unusable as a missing one", got, wantMissingEvalSuite)
	}
}

func TestLoad_HoldoutSuiteWithNoCasesKey_RejectedAsMissing(t *testing.T) {
	dir := filepath.Join("testdata", "holdout-cases-without-command")
	onriseHome := t.TempDir()

	suiteDir := filepath.Join(onriseHome, "scenarios", "holdout-cases-without-command-factory", "eval")
	writeFile(t, filepath.Join(suiteDir, "suite.yaml"), "name: eval\nminSatisfaction: 0.8\n")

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
	if got := unsupported[0].Field; got != wantMissingEvalSuite {
		t.Errorf("unsupported[0].Field = %q, want %q: a missing cases key makes the suite as unusable as a missing one", got, wantMissingEvalSuite)
	}
}

func TestLoad_HoldoutCaseCommandVariants_Rejected(t *testing.T) {
	tests := []struct {
		name        string
		caseContent string
	}{
		{"Missing", "title: Case\nacceptance: It works.\n"},
		{"Null", "title: Case\nacceptance: It works.\ncommand: null\n"},
		{"Empty", "title: Case\nacceptance: It works.\ncommand: \"\"\n"},
		{"NonString", "title: Case\nacceptance: It works.\ncommand: [make, test]\n"},
		{"Int", "title: Case\nacceptance: It works.\ncommand: 42\n"},
		{"Bool", "title: Case\nacceptance: It works.\ncommand: true\n"},
		{"Float", "title: Case\nacceptance: It works.\ncommand: 1.5\n"},
		{"WhitespaceOnly", "title: Case\nacceptance: It works.\ncommand: \"   \"\n"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := filepath.Join("testdata", "holdout-cases-without-command")
			onriseHome := t.TempDir()

			suiteDir := filepath.Join(onriseHome, "scenarios", "holdout-cases-without-command-factory", "eval")
			writeFile(t, filepath.Join(suiteDir, "suite.yaml"), "name: eval\nminSatisfaction: 0.8\ncases: [bad]\n")
			writeFile(t, filepath.Join(suiteDir, "cases", "bad.yaml"), tt.caseContent)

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

			want := "scenarios/eval/cases/bad/command"
			if got := unsupported[0].Field; got != want {
				t.Errorf("unsupported[0].Field = %q, want %q", got, want)
			}
		})
	}
}

func TestLoad_HoldoutCaseCommandQuotedNumber_Accepted(t *testing.T) {
	dir := filepath.Join("testdata", "valid", "multi-stage-holdout")
	onriseHome := t.TempDir()

	suiteDir := filepath.Join(onriseHome, "scenarios", "multi-stage-factory", "regression")
	writeFile(t, filepath.Join(suiteDir, "suite.yaml"), "name: regression\nminSatisfaction: 0.9\ncases: [smoke]\n")
	writeFile(t, filepath.Join(suiteDir, "cases", "smoke.yaml"),
		"title: Smoke case\nacceptance: It still works.\ncommand: \"42\"\n")

	_, errs, unsupported, err := Load(dir, onriseHome)
	if err != nil {
		t.Fatalf("Load: unexpected error %v", err)
	}
	if len(errs) != 0 {
		t.Fatalf("Load errs = %v, want empty", errs)
	}
	if len(unsupported) != 0 {
		t.Fatalf("Load unsupported = %v, want empty: a quoted \"42\" is a YAML string and must pass as a command", unsupported)
	}
}
