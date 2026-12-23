package scenario

import (
	"bytes"
	"errors"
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

// widenSuitePermissions chmods suite's own directory to 0755 and its
// suite.yaml to 0644, the two entries every test below tightens back.
func widenSuitePermissions(t *testing.T, home, factory, suite string) (suiteDir, suiteYAML string) {
	t.Helper()
	suiteDir = filepath.Join(home, "scenarios", factory, suite)
	if err := os.Chmod(suiteDir, 0o755); err != nil { //nolint:gosec // deliberately wide: these tests assert readSuite tightens it back to 0700
		t.Fatalf("Chmod suite dir: %v", err)
	}
	suiteYAML = filepath.Join(suiteDir, "suite.yaml")
	if err := os.Chmod(suiteYAML, 0o644); err != nil { //nolint:gosec // deliberately wide: these tests assert readSuite tightens it back to 0600
		t.Fatalf("Chmod suite.yaml: %v", err)
	}
	return suiteDir, suiteYAML
}

func TestReadSuite_TightensWiderPermissionsWithOneAggregatedWarning(t *testing.T) {
	home, factory, suite := newFixture(t)
	suiteDir, suiteYAML := widenSuitePermissions(t, home, factory, suite)

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	if _, _, err := readSuite(home, factory, suite, logger); err != nil {
		t.Fatalf("readSuite: %v", err)
	}

	out := buf.String()
	if got := strings.Count(out, "level=WARN"); got != 1 {
		t.Fatalf("warning count = %d, want 1; log: %s", got, out)
	}
	for _, want := range []string{filepath.Join(factory, suite), filepath.Join(factory, suite, "suite.yaml")} {
		if !strings.Contains(out, want) {
			t.Errorf("warning record missing path %q; log: %s", want, out)
		}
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

func TestReadSuite_TightensPermissionsEvenWhenReadFails(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(t *testing.T, home, factory, suite string)
		wantErr error
	}{
		{
			name: "schema invalid",
			mutate: func(t *testing.T, home, factory, suite string) {
				writeSuiteFiles(t, home, factory, suite, "name: demo\ncases:\n  - case1\n", map[string]string{"case1.yaml": validCaseYAML})
			},
			wantErr: ErrSuiteInvalid,
		},
		{
			name: "missing case",
			mutate: func(t *testing.T, home, factory, suite string) {
				casePath := filepath.Join(home, "scenarios", factory, suite, "cases", "case1.yaml")
				if err := os.Remove(casePath); err != nil {
					t.Fatalf("Remove: %v", err)
				}
			},
			wantErr: ErrCaseNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			home, factory, suite := newFixture(t)
			tt.mutate(t, home, factory, suite)
			suiteDir, _ := widenSuitePermissions(t, home, factory, suite)

			logger, warnCount := countWarnings(t)
			if _, _, err := readSuite(home, factory, suite, logger); !errors.Is(err, tt.wantErr) {
				t.Fatalf("readSuite error = %v, want %v", err, tt.wantErr)
			}
			if got := warnCount(); got != 1 {
				t.Errorf("warning count = %d, want 1", got)
			}

			info, err := os.Stat(suiteDir)
			if err != nil {
				t.Fatalf("Stat: %v", err)
			}
			if got := info.Mode().Perm(); got != 0o700 {
				t.Errorf("suite dir mode = %o, want 0700 even though the read failed", got)
			}
		})
	}
}
