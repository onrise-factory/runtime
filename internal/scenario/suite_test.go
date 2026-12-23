package scenario

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

const validSuiteYAML = "name: demo\nminSatisfaction: 1\ncases:\n  - case1\n"

const validCaseYAML = "title: Case One\nacceptance: It works\ncommand: \"true\"\n"

// newFixture builds a minimal ONRISE_HOME tree with one valid suite
// ("demo", under factory "acme") holding one valid case ("case1"),
// and returns the ONRISE_HOME root plus the factory/suite names.
func newFixture(t *testing.T) (home, factory, suite string) {
	t.Helper()
	home = t.TempDir()
	factory, suite = "acme", "demo"
	writeSuiteFiles(t, home, factory, suite, validSuiteYAML, map[string]string{"case1.yaml": validCaseYAML})
	return home, factory, suite
}

// writeSuiteFiles (re)writes ONRISE_HOME/scenarios/<factory>/<suite>/suite.yaml
// and each named case file under its cases/ directory.
func writeSuiteFiles(t *testing.T, home, factory, suite, suiteYAML string, cases map[string]string) {
	t.Helper()
	suiteDir := filepath.Join(home, "scenarios", factory, suite)
	casesDir := filepath.Join(suiteDir, "cases")
	if err := os.MkdirAll(casesDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	writeFile(t, filepath.Join(suiteDir, "suite.yaml"), suiteYAML, 0o600)
	for name, content := range cases {
		writeFile(t, filepath.Join(casesDir, name), content, 0o600)
	}
}

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatalf("WriteFile %s: %v", path, err)
	}
}

func TestReadSuite_MissingSuiteReturnsErrSuiteNotFound(t *testing.T) {
	home := t.TempDir()

	if _, _, err := readSuite(home, "acme", "demo", slog.Default()); !errors.Is(err, ErrSuiteNotFound) {
		t.Errorf("readSuite error = %v, want ErrSuiteNotFound", err)
	}
}

func TestReadSuite_SchemaInvalidSuiteReturnsErrSuiteInvalid(t *testing.T) {
	home, factory, suite := newFixture(t)
	writeSuiteFiles(t, home, factory, suite, "name: demo\ncases:\n  - case1\n", map[string]string{"case1.yaml": validCaseYAML})

	if _, _, err := readSuite(home, factory, suite, slog.Default()); !errors.Is(err, ErrSuiteInvalid) {
		t.Errorf("readSuite error = %v, want ErrSuiteInvalid", err)
	}
}

func TestReadSuite_SchemaInvalidCaseReturnsErrSuiteInvalid(t *testing.T) {
	home, factory, suite := newFixture(t)
	writeSuiteFiles(t, home, factory, suite, validSuiteYAML, map[string]string{"case1.yaml": "title: Case One\ncommand: \"true\"\n"})

	if _, _, err := readSuite(home, factory, suite, slog.Default()); !errors.Is(err, ErrSuiteInvalid) {
		t.Errorf("readSuite error = %v, want ErrSuiteInvalid", err)
	}
}

func TestReadSuite_UnusableCaseReturnsErrCaseNotFound(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, casePath string)
	}{
		{name: "missing", setup: func(t *testing.T, casePath string) {
			if err := os.Remove(casePath); err != nil {
				t.Fatalf("Remove: %v", err)
			}
		}},
		{name: "directory", setup: func(t *testing.T, casePath string) {
			if err := os.Remove(casePath); err != nil {
				t.Fatalf("Remove: %v", err)
			}
			if err := os.Mkdir(casePath, 0o700); err != nil {
				t.Fatalf("Mkdir: %v", err)
			}
		}},
		{name: "mode0000", setup: func(t *testing.T, casePath string) {
			if os.Geteuid() == 0 {
				t.Skip("mode 0000 is still readable as root")
			}
			if err := os.Chmod(casePath, 0o000); err != nil {
				t.Fatalf("Chmod: %v", err)
			}
			t.Cleanup(func() { _ = os.Chmod(casePath, 0o600) })
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home, factory, suite := newFixture(t)
			casePath := filepath.Join(home, "scenarios", factory, suite, "cases", "case1.yaml")
			tt.setup(t, casePath)

			if _, _, err := readSuite(home, factory, suite, slog.Default()); !errors.Is(err, ErrCaseNotFound) {
				t.Errorf("readSuite error = %v, want ErrCaseNotFound", err)
			}
		})
	}
}

func TestReadSuite_BlankCommandReturnsErrSuiteInvalid(t *testing.T) {
	home, factory, suite := newFixture(t)
	// command omitted entirely, not an empty or whitespace string: the
	// schema's own pattern on "command" (\S, at least one non-blank
	// character) already rejects any blank value when the field is
	// present, so every blank string would pass without exercising
	// this package's own strings.TrimSpace check. command is optional
	// in the schema, so omitting it bypasses that pattern and reaches
	// this package's check instead.
	writeSuiteFiles(t, home, factory, suite, validSuiteYAML, map[string]string{"case1.yaml": "title: Case One\nacceptance: It works\n"})

	if _, _, err := readSuite(home, factory, suite, slog.Default()); !errors.Is(err, ErrSuiteInvalid) {
		t.Errorf("readSuite error = %v, want ErrSuiteInvalid", err)
	}
}

func TestReadSuite_SymlinkAtEachLevelReturnsErrInvalidName(t *testing.T) {
	tests := []struct {
		name string
		link func(t *testing.T, home, factory, suite string)
	}{
		{name: "factory", link: func(t *testing.T, home, factory, suite string) {
			factoryDir := filepath.Join(home, "scenarios", factory)
			realDir := factoryDir + "-real"
			if err := os.Rename(factoryDir, realDir); err != nil {
				t.Fatalf("Rename: %v", err)
			}
			if err := os.Symlink(realDir, factoryDir); err != nil {
				t.Fatalf("Symlink: %v", err)
			}
		}},
		{name: "suite", link: func(t *testing.T, home, factory, suite string) {
			suiteDir := filepath.Join(home, "scenarios", factory, suite)
			realDir := suiteDir + "-real"
			if err := os.Rename(suiteDir, realDir); err != nil {
				t.Fatalf("Rename: %v", err)
			}
			if err := os.Symlink(realDir, suiteDir); err != nil {
				t.Fatalf("Symlink: %v", err)
			}
		}},
		{name: "cases", link: func(t *testing.T, home, factory, suite string) {
			casesDir := filepath.Join(home, "scenarios", factory, suite, "cases")
			realDir := casesDir + "-real"
			if err := os.Rename(casesDir, realDir); err != nil {
				t.Fatalf("Rename: %v", err)
			}
			if err := os.Symlink(realDir, casesDir); err != nil {
				t.Fatalf("Symlink: %v", err)
			}
		}},
		{name: "suite.yaml", link: func(t *testing.T, home, factory, suite string) {
			suiteYAML := filepath.Join(home, "scenarios", factory, suite, "suite.yaml")
			realFile := suiteYAML + "-real"
			if err := os.Rename(suiteYAML, realFile); err != nil {
				t.Fatalf("Rename: %v", err)
			}
			if err := os.Symlink(realFile, suiteYAML); err != nil {
				t.Fatalf("Symlink: %v", err)
			}
		}},
		{name: "case file", link: func(t *testing.T, home, factory, suite string) {
			caseFile := filepath.Join(home, "scenarios", factory, suite, "cases", "case1.yaml")
			realFile := caseFile + "-real"
			if err := os.Rename(caseFile, realFile); err != nil {
				t.Fatalf("Rename: %v", err)
			}
			if err := os.Symlink(realFile, caseFile); err != nil {
				t.Fatalf("Symlink: %v", err)
			}
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home, factory, suite := newFixture(t)
			tt.link(t, home, factory, suite)

			if _, _, err := readSuite(home, factory, suite, slog.Default()); !errors.Is(err, ErrInvalidName) {
				t.Errorf("readSuite error = %v, want ErrInvalidName", err)
			}
		})
	}
}

func TestReadSuite_UnlistedCaseFileIsIgnored(t *testing.T) {
	home, factory, suite := newFixture(t)
	strayPath := filepath.Join(home, "scenarios", factory, suite, "cases", "stray.yaml")
	writeFile(t, strayPath, "this is not valid CSFS case content\n", 0o600)

	if _, _, err := readSuite(home, factory, suite, slog.Default()); err != nil {
		t.Errorf("readSuite error = %v, want nil (stray unlisted case file must be ignored)", err)
	}
}

func TestReadSuite_RemovesPrivateCopy(t *testing.T) {
	home, factory, suite := newFixture(t)

	if _, _, err := readSuite(home, factory, suite, slog.Default()); err != nil {
		t.Fatalf("readSuite: %v", err)
	}
	assertNoCheckEntries(t, filepath.Join(home, "scenarios"))

	// And on a failing (ErrSuiteInvalid) read.
	writeSuiteFiles(t, home, factory, suite, "name: demo\ncases:\n  - case1\n", map[string]string{"case1.yaml": validCaseYAML})
	if _, _, err := readSuite(home, factory, suite, slog.Default()); !errors.Is(err, ErrSuiteInvalid) {
		t.Fatalf("readSuite error = %v, want ErrSuiteInvalid", err)
	}
	assertNoCheckEntries(t, filepath.Join(home, "scenarios"))
}

func assertNoCheckEntries(t *testing.T, scenariosDir string) {
	t.Helper()
	entries, err := os.ReadDir(scenariosDir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if len(e.Name()) >= 7 && e.Name()[:7] == ".check-" {
			t.Errorf("leftover validation copy: %s", e.Name())
		}
	}
}
