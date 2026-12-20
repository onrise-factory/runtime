package file_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/onrise-factory/runtime/internal/signer/file"
)

func TestFileSigner_FirstUse_GeneratesKey(t *testing.T) {
	home := t.TempDir()

	signer, err := file.New(file.WithHome(home))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	dirInfo, err := os.Stat(filepath.Join(home, "keys"))
	if err != nil {
		t.Fatalf("stat keys dir: %v", err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Errorf("keys dir mode = %o, want %o", got, 0o700)
	}

	keyInfo, err := os.Stat(filepath.Join(home, "keys", "ed25519"))
	if err != nil {
		t.Fatalf("stat key file: %v", err)
	}
	if got := keyInfo.Mode().Perm(); got != 0o600 {
		t.Errorf("key file mode = %o, want %o", got, 0o600)
	}
	if got := keyInfo.Size(); got != 64 {
		t.Errorf("key file size = %d, want 64", got)
	}

	keyID, pub, err := signer.KeyID(context.Background())
	if err != nil {
		t.Fatalf("KeyID: %v", err)
	}
	if len(keyID) != 64 {
		t.Errorf("keyID length = %d, want 64", len(keyID))
	}
	if len(pub) != 32 {
		t.Errorf("public key length = %d, want 32", len(pub))
	}
}
