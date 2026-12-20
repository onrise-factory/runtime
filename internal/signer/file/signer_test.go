package file_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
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

func TestFileSigner_KeyID_MatchesSHA256OfPublicKey(t *testing.T) {
	signer, err := file.New(file.WithHome(t.TempDir()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	keyID, pub, err := signer.KeyID(context.Background())
	if err != nil {
		t.Fatalf("KeyID: %v", err)
	}

	sum := sha256.Sum256(pub)
	want := hex.EncodeToString(sum[:])
	if keyID != want {
		t.Errorf("keyID = %q, want %q", keyID, want)
	}
}

func TestFileSigner_SignVerify_RoundTrip(t *testing.T) {
	signer, err := file.New(file.WithHome(t.TempDir()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	data := []byte("evidence envelope payload")
	sig, err := signer.Sign(context.Background(), data)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	_, pub, err := signer.KeyID(context.Background())
	if err != nil {
		t.Fatalf("KeyID: %v", err)
	}

	if !ed25519.Verify(pub, data, sig) {
		t.Error("ed25519.Verify failed against the signer's own public key")
	}
}

func TestFileSigner_SignVerify_WrongKeyFails(t *testing.T) {
	signer, err := file.New(file.WithHome(t.TempDir()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	data := []byte("evidence envelope payload")
	sig, err := signer.Sign(context.Background(), data)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	otherPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate independent key: %v", err)
	}

	if ed25519.Verify(otherPub, data, sig) {
		t.Error("ed25519.Verify succeeded against an unrelated public key, want it to fail")
	}
}
