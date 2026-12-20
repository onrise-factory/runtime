package fs_test

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onrise-factory/runtime/internal/blob/fs"
)

func TestNew_DefaultsUnderONRISE_HOME(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("ONRISE_HOME", tmpDir)

	store, err := fs.New()
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	blobsDir := filepath.Join(tmpDir, "blobs")
	info, err := os.Stat(blobsDir)
	if err != nil {
		t.Fatalf("stat %s: %v", blobsDir, err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Errorf("blobs dir mode = %o, want %o", got, 0o700)
	}

	if err := store.Put(context.Background(), "k", bytes.NewReader([]byte("v"))); err != nil {
		t.Fatalf("Put: %v", err)
	}
}

func TestNew_TightensWidePermissionsWithOneWarning(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o755); err != nil { //nolint:gosec // deliberately wide: this test asserts New tightens it back to 0700
		t.Fatalf("chmod: %v", err)
	}

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))

	_, err := fs.New(fs.WithRoot(root), fs.WithLogger(logger))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	info, err := os.Stat(root)
	if err != nil {
		t.Fatalf("stat %s: %v", root, err)
	}
	if got := info.Mode().Perm(); got != 0o700 {
		t.Errorf("root mode = %o, want %o", got, 0o700)
	}

	output := buf.String()
	if warnCount := strings.Count(output, "level=WARN"); warnCount != 1 {
		t.Errorf("warning count = %d, want 1; output: %s", warnCount, output)
	}
}
