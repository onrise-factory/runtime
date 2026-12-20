package file_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/signer/file"
)

func writeSentinelKey(t *testing.T, home string) []byte {
	t.Helper()

	keysDir := filepath.Join(home, "keys")
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		t.Fatalf("mkdir keys: %v", err)
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate sentinel key: %v", err)
	}
	keyPath := filepath.Join(keysDir, "ed25519")
	if err := os.WriteFile(keyPath, priv, 0o600); err != nil {
		t.Fatalf("write sentinel key: %v", err)
	}
	return priv
}

func TestFileSigner_SecondCall_DoesNotOverwrite(t *testing.T) {
	home := t.TempDir()
	sentinel := writeSentinelKey(t, home)

	if _, err := file.New(file.WithHome(home)); err != nil {
		t.Fatalf("New: %v", err)
	}

	got, err := os.ReadFile(filepath.Join(home, "keys", "ed25519")) //nolint:gosec // test-only: path built from t.TempDir(), no attacker-controlled input
	if err != nil {
		t.Fatalf("read key file: %v", err)
	}
	if string(got) != string(sentinel) {
		t.Errorf("key file was overwritten: got %x, want %x", got, sentinel)
	}
}

func TestFileSigner_ConcurrentFirstUse_OneKeySurvives(t *testing.T) {
	home := t.TempDir()

	const n = 8
	var wg sync.WaitGroup
	keyIDs := make([]string, n)
	errs := make([]error, n)

	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			signer, err := file.New(file.WithHome(home))
			if err != nil {
				errs[i] = err
				return
			}
			keyID, _, err := signer.KeyID(context.Background())
			if err != nil {
				errs[i] = err
				return
			}
			keyIDs[i] = keyID
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("goroutine %d: New/KeyID failed: %v", i, err)
		}
	}
	for i, id := range keyIDs {
		if id != keyIDs[0] {
			t.Errorf("goroutine %d keyID = %q, want %q (same as goroutine 0)", i, id, keyIDs[0])
		}
	}

	entries, err := os.ReadDir(filepath.Join(home, "keys"))
	if err != nil {
		t.Fatalf("read keys dir: %v", err)
	}
	if len(entries) != 1 {
		t.Errorf("keys dir has %d entries, want 1", len(entries))
	}
}

func TestFileSigner_RefusesShortKeyFile(t *testing.T) {
	home := t.TempDir()
	keysDir := filepath.Join(home, "keys")
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		t.Fatalf("mkdir keys: %v", err)
	}
	keyPath := filepath.Join(keysDir, "ed25519")
	short := []byte("too-short")
	if err := os.WriteFile(keyPath, short, 0o600); err != nil {
		t.Fatalf("write short key: %v", err)
	}

	start := time.Now()
	_, err := file.New(file.WithHome(home))
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("New: want error for short key file, got nil")
	}
	if elapsed < 1500*time.Millisecond {
		t.Errorf("New returned after %v, want it to retry for close to 2s before giving up", elapsed)
	}

	got, rerr := os.ReadFile(keyPath) //nolint:gosec // test-only: path built from t.TempDir(), no attacker-controlled input
	if rerr != nil {
		t.Fatalf("read key file: %v", rerr)
	}
	if string(got) != string(short) {
		t.Errorf("short key file was modified: got %x, want %x", got, short)
	}
}

func TestFileSigner_RefusesCorruptKeyFile(t *testing.T) {
	home := t.TempDir()
	keysDir := filepath.Join(home, "keys")
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		t.Fatalf("mkdir keys: %v", err)
	}
	keyPath := filepath.Join(keysDir, "ed25519")

	// 64 bytes, but the stored public half does not match the seed.
	malformed := make([]byte, 64)
	if _, err := rand.Read(malformed); err != nil {
		t.Fatalf("rand.Read: %v", err)
	}

	if err := os.WriteFile(keyPath, malformed, 0o600); err != nil {
		t.Fatalf("write malformed key: %v", err)
	}

	_, err := file.New(file.WithHome(home))
	if err == nil {
		t.Fatal("New: want error for malformed key file, got nil")
	}

	got, rerr := os.ReadFile(keyPath) //nolint:gosec // test-only: path built from t.TempDir(), no attacker-controlled input
	if rerr != nil {
		t.Fatalf("read key file: %v", rerr)
	}
	if string(got) != string(malformed) {
		t.Error("malformed key file was modified")
	}
}

func TestFileSigner_CleansUpFailedCreate_OnCloseFailure(t *testing.T) {
	home := t.TempDir()
	boom := errors.New("boom")

	_, err := file.New(file.WithHome(home), file.WithCloseHook(func() error { return boom }))
	if err == nil {
		t.Fatal("New: want error when Close fails, got nil")
	}
	if !errors.Is(err, boom) {
		t.Errorf("error = %v, want it to wrap %v", err, boom)
	}

	entries, rerr := os.ReadDir(filepath.Join(home, "keys"))
	if rerr != nil {
		t.Fatalf("read keys dir: %v", rerr)
	}
	if len(entries) != 0 {
		t.Errorf("keys dir has %d entries after a failed close, want 0 (no key file left behind)", len(entries))
	}
}
