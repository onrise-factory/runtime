package file_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onrise-factory/runtime/internal/signer/file"
)

// assertNoKeyLeak fails the test if any of captured (logger output,
// a command's stdout, its stderr, ...) or err's message contains the
// private key's raw 64 bytes, its raw 32-byte seed, or either one's
// hex or base64 encoding.
func assertNoKeyLeak(t *testing.T, label string, keyBytes []byte, err error, captured ...[]byte) {
	t.Helper()

	if len(keyBytes) == 0 {
		return
	}

	raw := [][]byte{keyBytes}
	encodings := []string{
		hex.EncodeToString(keyBytes),
		base64.StdEncoding.EncodeToString(keyBytes),
	}
	if len(keyBytes) == ed25519.PrivateKeySize {
		seed := keyBytes[:32]
		raw = append(raw, seed)
		encodings = append(encodings, hex.EncodeToString(seed), base64.StdEncoding.EncodeToString(seed))
	}

	check := func(source string, data []byte) {
		for _, r := range raw {
			if bytes.Contains(data, r) {
				t.Errorf("%s: %s contains the raw private key bytes", label, source)
			}
		}
		str := string(data)
		for _, enc := range encodings {
			if strings.Contains(str, enc) {
				t.Errorf("%s: %s contains an encoding of the private key", label, source)
			}
		}
	}

	for _, data := range captured {
		check("captured output", data)
	}
	if err != nil {
		check("error message", []byte(err.Error()))
	}
}

// buildOnriseBinary builds the real onrise CLI once, so the never-
// logged test can drive the actual "onrise key public" command path,
// not just the signer package directly.
func buildOnriseBinary(t *testing.T) string {
	t.Helper()

	binPath := filepath.Join(t.TempDir(), "onrise")
	cmd := exec.Command("go", "build", "-o", binPath, "../../../cmd/onrise") //nolint:gosec // test-only: fixed args, t.TempDir() path
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build onrise: %v\n%s", err, out)
	}
	return binPath
}

// runOnrise runs the built onrise binary with ONRISE_HOME=home and
// args, capturing stdout and stderr separately.
func runOnrise(t *testing.T, binPath, home string, args ...string) (stdout, stderr []byte, exitCode int) {
	t.Helper()

	cmd := exec.Command(binPath, args...) //nolint:gosec // test-only: binPath is the binary this test just built
	cmd.Env = append(os.Environ(), "ONRISE_HOME="+home)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	err := cmd.Run()
	if err == nil {
		return outBuf.Bytes(), errBuf.Bytes(), 0
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("run onrise: %v", err)
	}
	return outBuf.Bytes(), errBuf.Bytes(), exitErr.ExitCode()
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
		assertNoKeyLeak(t, "fresh create", keyBytes, nil, buf.Bytes())

		_, _, kerr := signer.KeyID(context.Background())
		if kerr != nil {
			t.Fatalf("KeyID: %v", kerr)
		}
		assertNoKeyLeak(t, "KeyID", keyBytes, kerr, buf.Bytes())

		_, serr := signer.Sign(context.Background(), []byte("data"))
		if serr != nil {
			t.Fatalf("Sign: %v", serr)
		}
		assertNoKeyLeak(t, "Sign", keyBytes, serr, buf.Bytes())
	})

	t.Run("load existing", func(t *testing.T) {
		home := t.TempDir()
		sentinel := writeSentinelKey(t, home)
		var buf bytes.Buffer
		logger := log.New(&buf, "", 0)

		if _, err := file.New(file.WithHome(home), file.WithLogger(logger)); err != nil {
			t.Fatalf("New: %v", err)
		}
		assertNoKeyLeak(t, "load existing", sentinel, nil, buf.Bytes())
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
		assertNoKeyLeak(t, "wide file mode", sentinel, err, buf.Bytes())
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
		assertNoKeyLeak(t, "wide dir mode", sentinel, err, buf.Bytes())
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
		assertNoKeyLeak(t, "owner mismatch", sentinel, err, buf.Bytes())
	})

	t.Run("forbidden path", func(t *testing.T) {
		home := t.TempDir()
		linkKeysInto(t, home, "worktrees")

		// A real key sitting at the resolved (forbidden) location,
		// so there are real bytes that could leak if the check ever
		// touched them, rather than asserting against nothing.
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatalf("generate key: %v", err)
		}
		keyPath := filepath.Join(home, "worktrees", "run-1", "ed25519")
		if err := os.WriteFile(keyPath, priv, 0o600); err != nil {
			t.Fatalf("write key: %v", err)
		}

		var buf bytes.Buffer
		logger := log.New(&buf, "", 0)

		_, ferr := file.New(file.WithHome(home), file.WithLogger(logger))
		if ferr == nil {
			t.Fatal("New: want error")
		}
		assertNoKeyLeak(t, "forbidden path", priv, ferr, buf.Bytes())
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
		assertNoKeyLeak(t, "corrupt key", malformed, err, buf.Bytes())
	})

	binPath := buildOnriseBinary(t)

	t.Run("cli text", func(t *testing.T) {
		home := t.TempDir()

		stdout, stderr, code := runOnrise(t, binPath, home, "key", "public")
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stdout=%s stderr=%s)", code, stdout, stderr)
		}

		keyBytes, rerr := os.ReadFile(filepath.Join(home, "keys", "ed25519")) //nolint:gosec // test-only: path built from t.TempDir()
		if rerr != nil {
			t.Fatalf("read key file: %v", rerr)
		}
		assertNoKeyLeak(t, "cli text", keyBytes, nil, stdout, stderr)
	})

	t.Run("cli json", func(t *testing.T) {
		home := t.TempDir()

		stdout, stderr, code := runOnrise(t, binPath, home, "key", "public", "--json")
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stdout=%s stderr=%s)", code, stdout, stderr)
		}

		keyBytes, rerr := os.ReadFile(filepath.Join(home, "keys", "ed25519")) //nolint:gosec // test-only: path built from t.TempDir()
		if rerr != nil {
			t.Fatalf("read key file: %v", rerr)
		}
		assertNoKeyLeak(t, "cli json", keyBytes, nil, stdout, stderr)
	})

	t.Run("cli forbidden path refusal", func(t *testing.T) {
		home := t.TempDir()
		linkKeysInto(t, home, "worktrees")

		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatalf("generate key: %v", err)
		}
		keyPath := filepath.Join(home, "worktrees", "run-1", "ed25519")
		if err := os.WriteFile(keyPath, priv, 0o600); err != nil {
			t.Fatalf("write key: %v", err)
		}

		stdout, stderr, code := runOnrise(t, binPath, home, "key", "public")
		if code == 0 {
			t.Fatalf("exit code = 0, want non-zero for a forbidden-path refusal (stdout=%s stderr=%s)", stdout, stderr)
		}
		assertNoKeyLeak(t, "cli forbidden path refusal", priv, nil, stdout, stderr)
	})
}
