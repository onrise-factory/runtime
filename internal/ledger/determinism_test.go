package ledger_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/onrise-factory/runtime/internal/ledger"
)

// deterministicSigner returns a fakeSigner backed by a fixed Ed25519
// seed, so every test run produces the same key and the same
// signature over the same message.
func deterministicSigner(keyID string) *fakeSigner {
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = byte(i)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	return &fakeSigner{pub: priv.Public().(ed25519.PublicKey), priv: priv, keyID: keyID}
}

func buildAndSignJSON(t *testing.T, in ledger.Input, signer *fakeSigner) []byte {
	t.Helper()
	stmt, err := ledger.Build(in)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	env, err := ledger.Sign(context.Background(), signer, stmt)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	data, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	return data
}

func TestBuildAndSign_IsByteIdenticalAcrossCalls(t *testing.T) {
	in := baseValidInput()
	signer := deterministicSigner("golden-key")

	first := buildAndSignJSON(t, in, signer)
	second := buildAndSignJSON(t, in, signer)

	if !bytes.Equal(first, second) {
		t.Fatalf("two Build+Sign calls on the same input produced different bytes:\n%s\n---\n%s", first, second)
	}

	goldenPath := filepath.Join("testdata", "golden_envelope.json")
	golden, err := os.ReadFile(goldenPath) //nolint:gosec // goldenPath is this test's own fixed testdata path, not external input
	if err != nil {
		t.Fatalf("read golden file: %v", err)
	}
	if !bytes.Equal(bytes.TrimSpace(golden), first) {
		t.Errorf("envelope no longer matches %s (field order or formatting changed):\ngot:  %s\nwant: %s", goldenPath, first, golden)
	}
}
