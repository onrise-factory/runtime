package sqlite_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

// TestOpen_DefaultHomeIsOnriseUnderHOME proves resolveRoot's fallback
// branch: with ONRISE_HOME unset, Open resolves under
// "<HOME>/.onrise", not just under an explicit WithRoot or ONRISE_HOME
// override (covered by TestOpen_DefaultsUnderONRISE_HOME).
func TestOpen_DefaultHomeIsOnriseUnderHOME(t *testing.T) {
	t.Setenv("ONRISE_HOME", "")
	home := t.TempDir()
	t.Setenv("HOME", home)

	store, err := sqlite.Open(context.Background())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = store.Close() }()

	dbPath := filepath.Join(home, ".onrise", "onrise.db")
	if _, err := os.Stat(dbPath); err != nil {
		t.Errorf("stat %s: %v", dbPath, err)
	}
}
