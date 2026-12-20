package file_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onrise-factory/runtime/internal/signer/file"
)

// assertNoKeyLeak fails the test if buf's captured logger output, or
// err's message, contains the hex or base64 encoding of keyBytes (the
// private key's 64 raw bytes) or of its leading 32-byte seed.
func assertNoKeyLeak(t *testing.T, label string, buf *bytes.Buffer, err error, keyBytes []byte) {
	t.Helper()

	if len(keyBytes) == 0 {
		return
	}

	encodings := []string{
		hex.EncodeToString(keyBytes),
		base64.StdEncoding.EncodeToString(keyBytes),
	}
	if len(keyBytes) == ed25519.PrivateKeySize {
		seed := keyBytes[:32]
		encodings = append(encodings, hex.EncodeToString(seed), base64.StdEncoding.EncodeToString(seed))
	}

	captured := buf.String()
	for _, enc := range encodings {
		if strings.Contains(captured, enc) {
			t.Errorf("%s: logger output contains an encoding of the private key", label)
		}
		if err != nil && strings.Contains(err.Error(), enc) {
			t.Errorf("%s: error message contains an encoding of the private key: %v", label, err)
		}
	}
}

func TestFileSigner_PrivateKeyNeverLogged(t *testing.T) {
	t.Run("fresh create", func(t *testing.T) {
		home := t.TempDir()
		var buf bytes.Buffer
		logger := log.New(&buf, "", 0)

		signer, err := file.New(file.WithHome(home), file.WithLogger(logger))
		if err != nil {
			t.Fatalf("New: %v", err)
		}

		keyBytes, rerr := os.ReadFile(filepath.Join(home, "keys", "ed25519")) //nolint:gosec // test-only: path built from t.TempDir()
		if rerr != nil {
			t.Fatalf("read key file: %v", rerr)
		}
		assertNoKeyLeak(t, "fresh create", &buf, nil, keyBytes)

		_, _, kerr := signer.KeyID(context.Background())
		if kerr != nil {
			t.Fatalf("KeyID: %v", kerr)
		}
		assertNoKeyLeak(t, "KeyID", &buf, kerr, keyBytes)

		_, serr := signer.Sign(context.Background(), []byte("data"))
		if serr != nil {
			t.Fatalf("Sign: %v", serr)
		}
		assertNoKeyLeak(t, "Sign", &buf, serr, keyBytes)
	})

	t.Run("load existing", func(t *testing.T) {
		home := t.TempDir()
		sentinel := writeSentinelKey(t, home)
		var buf bytes.Buffer
		logger := log.New(&buf, "", 0)

		if _, err := file.New(file.WithHome(home), file.WithLogger(logger)); err != nil {
			t.Fatalf("New: %v", err)
		}
		assertNoKeyLeak(t, "load existing", &buf, nil, sentinel)
	})

	t.Run("wide file mode", func(t *testing.T) {
		home := t.TempDir()
		sentinel := writeSentinelKey(t, home)
		keyPath := filepath.Join(home, "keys", "ed25519")
		if err := os.Chmod(keyPath, 0o644); err != nil { //nolint:gosec // deliberately wide: exercises the refusal path
			t.Fatalf("chmod: %v", err)
		}
		var buf bytes.Buffer
		logger := log.New(&buf, "", 0)

		_, err := file.New(file.WithHome(home), file.WithLogger(logger))
		if err == nil {
			t.Fatal("New: want error")
		}
		assertNoKeyLeak(t, "wide file mode", &buf, err, sentinel)
	})

	t.Run("wide dir mode", func(t *testing.T) {
		home := t.TempDir()
		sentinel := writeSentinelKey(t, home)
		keysDir := filepath.Join(home, "keys")
		if err := os.Chmod(keysDir, 0o755); err != nil { //nolint:gosec // deliberately wide: exercises the refusal path
			t.Fatalf("chmod: %v", err)
		}
		var buf bytes.Buffer
		logger := log.New(&buf, "", 0)

		_, err := file.New(file.WithHome(home), file.WithLogger(logger))
		if err == nil {
			t.Fatal("New: want error")
		}
		assertNoKeyLeak(t, "wide dir mode", &buf, err, sentinel)
	})

	t.Run("owner mismatch", func(t *testing.T) {
		home := t.TempDir()
		sentinel := writeSentinelKey(t, home)
		var buf bytes.Buffer
		logger := log.New(&buf, "", 0)
		check := func(string) (int, bool, error) { return os.Geteuid() + 1, true, nil }

		_, err := file.New(file.WithHome(home), file.WithLogger(logger), file.WithOwnerCheck(check))
		if err == nil {
			t.Fatal("New: want error")
		}
		assertNoKeyLeak(t, "owner mismatch", &buf, err, sentinel)
	})

	t.Run("forbidden path", func(t *testing.T) {
		home := t.TempDir()
		linkKeysInto(t, home, "worktrees")
		var buf bytes.Buffer
		logger := log.New(&buf, "", 0)

		_, err := file.New(file.WithHome(home), file.WithLogger(logger))
		if err == nil {
			t.Fatal("New: want error")
		}
		assertNoKeyLeak(t, "forbidden path", &buf, err, nil)
	})

	t.Run("corrupt key", func(t *testing.T) {
		home := t.TempDir()
		keysDir := filepath.Join(home, "keys")
		if err := os.MkdirAll(keysDir, 0o700); err != nil {
			t.Fatalf("mkdir keys: %v", err)
		}
		malformed := make([]byte, 64)
		if _, err := rand.Read(malformed); err != nil {
			t.Fatalf("rand.Read: %v", err)
		}
		keyPath := filepath.Join(keysDir, "ed25519")
		if err := os.WriteFile(keyPath, malformed, 0o600); err != nil {
			t.Fatalf("write malformed key: %v", err)
		}
		var buf bytes.Buffer
		logger := log.New(&buf, "", 0)

		_, err := file.New(file.WithHome(home), file.WithLogger(logger))
		if err == nil {
			t.Fatal("New: want error")
		}
		assertNoKeyLeak(t, "corrupt key", &buf, err, malformed)
	})
}
