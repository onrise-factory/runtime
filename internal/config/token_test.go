package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTokenStore_Token_GeneratesAndPersistsOnFirstUse(t *testing.T) {
	dir := t.TempDir()

	store, err := LoadTokenStore(WithHome(dir))
	if err != nil {
		t.Fatalf("LoadTokenStore: %v", err)
	}

	tok, err := store.Token()
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if len(tok) != tokenHexLength || !isValidTokenHex([]byte(tok)) {
		t.Fatalf("Token = %q, want %d lowercase-hex characters", tok, tokenHexLength)
	}

	path := filepath.Join(dir, tokenFileName)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat %s: %v", path, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("token file perm = %o, want %o", perm, 0o600)
	}

	onDisk, err := os.ReadFile(path) //nolint:gosec // test-only: path built from t.TempDir()
	if err != nil {
		t.Fatalf("ReadFile %s: %v", path, err)
	}
	if string(onDisk) != tok {
		t.Errorf("on-disk token %q != Token() return %q", onDisk, tok)
	}

	tok2, err := store.Token()
	if err != nil {
		t.Fatalf("Token (second call, same store): %v", err)
	}
	if tok2 != tok {
		t.Errorf("Token (second call) = %q, want identical %q (persisted, not regenerated)", tok2, tok)
	}

	other, err := LoadTokenStore(WithHome(dir))
	if err != nil {
		t.Fatalf("LoadTokenStore (second store, same dir): %v", err)
	}
	tok3, err := other.Token()
	if err != nil {
		t.Fatalf("Token (second store): %v", err)
	}
	if tok3 != tok {
		t.Errorf("Token (second store, same dir) = %q, want identical %q (persisted across reloads)", tok3, tok)
	}
}
