package fs_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/onrise-factory/runtime/internal/blob/fs"
)

// TestNew_DefaultHomeIsOnriseUnderHOME proves resolveRoot's fallback
// branch: with ONRISE_HOME unset, New resolves under "<HOME>/.onrise",
// not just under an explicit WithRoot or ONRISE_HOME override (covered
// by TestNew_DefaultsUnderONRISE_HOME).
func TestNew_DefaultHomeIsOnriseUnderHOME(t *testing.T) {
	t.Setenv("ONRISE_HOME", "")
	home := t.TempDir()
	t.Setenv("HOME", home)

	if _, err := fs.New(); err != nil {
		t.Fatalf("New: %v", err)
	}

	blobsDir := filepath.Join(home, ".onrise", "blobs")
	if _, err := os.Stat(blobsDir); err != nil {
		t.Errorf("stat %s: %v", blobsDir, err)
	}
}
