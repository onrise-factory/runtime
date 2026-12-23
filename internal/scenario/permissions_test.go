package scenario

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// countWarnings returns the number of WARN records a logger built
// around buf recorded during fn.
func countWarnings(t *testing.T) (logger *slog.Logger, warnCount func() int) {
	t.Helper()
	var buf bytes.Buffer
	h := slog.NewTextHandler(&buf, nil)
	logger = slog.New(h)
	return logger, func() int {
		return strings.Count(buf.String(), "level=WARN")
	}
}

func TestReadSuite_TightensWiderSuitePermissionsWithOneWarning(t *testing.T) {
	home, factory, suite := newFixture(t)
	suiteDir := filepath.Join(home, "scenarios", factory, suite)
	if err := os.Chmod(suiteDir, 0o755); err != nil { //nolint:gosec // deliberately wide: this test asserts readSuite tightens it back to 0700
		t.Fatalf("Chmod suite dir: %v", err)
	}
	suiteYAML := filepath.Join(suiteDir, "suite.yaml")
	if err := os.Chmod(suiteYAML, 0o644); err != nil { //nolint:gosec // deliberately wide: this test asserts readSuite tightens it back to 0600
		t.Fatalf("Chmod suite.yaml: %v", err)
	}

	logger, warnCount := countWarnings(t)
	if _, _, err := readSuite(home, factory, suite, logger); err != nil {
		t.Fatalf("readSuite: %v", err)
	}

	if got := warnCount(); got != 1 {
		t.Errorf("warning count = %d, want 1", got)
	}

	info, err := os.Stat(suiteDir)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Errorf("suite dir mode = %o, want 0700", got)
	}
	info, err = os.Stat(suiteYAML)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("suite.yaml mode = %o, want 0600", got)
	}
}

func TestReadSuite_NoWarningWhenAlreadyCorrect(t *testing.T) {
	home, factory, suite := newFixture(t)

	logger, warnCount := countWarnings(t)
	if _, _, err := readSuite(home, factory, suite, logger); err != nil {
		t.Fatalf("readSuite: %v", err)
	}

	if got := warnCount(); got != 0 {
		t.Errorf("warning count = %d, want 0", got)
	}
}

func TestReadSuite_WarningListsEveryTightenedPath(t *testing.T) {
	home, factory, suite := newFixture(t)
	suiteDir := filepath.Join(home, "scenarios", factory, suite)
	if err := os.Chmod(suiteDir, 0o755); err != nil { //nolint:gosec // deliberately wide: this test asserts readSuite tightens it back to 0700
		t.Fatalf("Chmod suite dir: %v", err)
	}
	suiteYAML := filepath.Join(suiteDir, "suite.yaml")
	if err := os.Chmod(suiteYAML, 0o644); err != nil { //nolint:gosec // deliberately wide: this test asserts readSuite tightens it back to 0600
		t.Fatalf("Chmod suite.yaml: %v", err)
	}

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	if _, _, err := readSuite(home, factory, suite, logger); err != nil {
		t.Fatalf("readSuite: %v", err)
	}

	out := buf.String()
	if strings.Count(out, "level=WARN") != 1 {
		t.Fatalf("expected exactly one WARN record, got log: %s", out)
	}
	for _, want := range []string{filepath.Join(factory, suite), filepath.Join(factory, suite, "suite.yaml")} {
		if !strings.Contains(out, want) {
			t.Errorf("warning record missing path %q; log: %s", want, out)
		}
	}
}
