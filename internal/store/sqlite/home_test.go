package sqlite_test

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

func TestOpen_DefaultsUnderONRISE_HOME(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("ONRISE_HOME", tmpDir)

	store, err := sqlite.Open(context.Background())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	dbPath := filepath.Join(tmpDir, "onrise.db")
	if _, err := os.Stat(dbPath); err != nil {
		t.Errorf("stat %s: %v", dbPath, err)
	}

	info, err := os.Stat(tmpDir)
	if err != nil {
		t.Fatalf("stat %s: %v", tmpDir, err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Errorf("tmpDir mode = %o, want %o", got, 0o700)
	}
}

func TestOpen_TightensWidePermissionsWithOneWarning(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o755); err != nil { //nolint:gosec // deliberately wide: this test asserts Open tightens it back to 0700
		t.Fatalf("chmod: %v", err)
	}

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))

	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(root), sqlite.WithLogger(logger))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	info, err := os.Stat(root)
	if err != nil {
		t.Fatalf("stat %s: %v", root, err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Errorf("root mode = %o, want %o", got, 0o700)
	}

	output := buf.String()
	warnCount := strings.Count(output, "level=WARN")
	if warnCount != 1 {
		t.Errorf("warning count = %d, want 1; output: %s", warnCount, output)
	}
	if !strings.Contains(output, root) {
		t.Errorf("warning does not name path %s; output: %s", root, output)
	}
}
