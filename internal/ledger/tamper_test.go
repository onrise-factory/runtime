package ledger_test

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/csfs-dev/csfs/validator"
	"github.com/onrise-factory/runtime/internal/ledger"
)

func TestWriter_TamperedPayloadFailsBothVerifyPaths(t *testing.T) {
	home := t.TempDir()
	w, err := ledger.NewWriter(ledger.WithHome(home))
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	signer := deterministicSigner("tamper-key")
	const runID = "run-tamper-1"

	in := baseValidInput()
	in.Run.ID = runID
	stmt, err := ledger.Build(in)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	env, err := ledger.Sign(context.Background(), signer, stmt)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if _, err := w.Write(runID, 0, env); err != nil {
		t.Fatalf("Write: %v", err)
	}

	origPath := filepath.Join(home, "evidence", runID, "0.dsse.json")
	origBytes, err := os.ReadFile(origPath) //nolint:gosec // origPath is a path this test built itself under t.TempDir()
	if err != nil {
		t.Fatalf("read original: %v", err)
	}

	var tree map[string]any
	if err := json.Unmarshal(origBytes, &tree); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	payloadB64, _ := tree["payload"].(string)
	payload, err := base64.StdEncoding.DecodeString(payloadB64)
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}

	tampered := append([]byte(nil), payload...)
	tampered[0] ^= 0xFF
	tree["payload"] = base64.StdEncoding.EncodeToString(tampered)

	tamperedBytes, err := json.Marshal(tree)
	if err != nil {
		t.Fatalf("marshal tampered envelope: %v", err)
	}

	// validator.ValidateFile matches a file's schema by its basename
	// (selectSchemaRef): the Writer's own "<seq>.dsse.json" name is not
	// one it recognizes, so both copies here use the
	// "evidence--<label>.json" naming conformance/ fixtures use.
	conformDir := t.TempDir()
	origCopyPath := filepath.Join(conformDir, "evidence--original.json")
	if err := os.WriteFile(origCopyPath, origBytes, 0o600); err != nil { //nolint:gosec // origCopyPath is a path this test built itself under t.TempDir()
		t.Fatalf("write original copy: %v", err)
	}
	tamperedPath := filepath.Join(conformDir, "evidence--tampered-payload.json")
	if err := os.WriteFile(tamperedPath, tamperedBytes, 0o600); err != nil {
		t.Fatalf("write tampered copy: %v", err)
	}

	_, pub, err := signer.KeyID(context.Background())
	if err != nil {
		t.Fatalf("KeyID: %v", err)
	}
	keys := map[string]ed25519.PublicKey{signer.keyID: ed25519.PublicKey(pub)}

	// (a) an independent PAE recompute + ed25519.Verify over the
	// tampered payload fails.
	pae := dssePAE(env.PayloadType, tampered)
	sigBytes, err := base64.StdEncoding.DecodeString(env.Signatures[0].Sig)
	if err != nil {
		t.Fatalf("decode sig: %v", err)
	}
	if ed25519.Verify(ed25519.PublicKey(pub), pae, sigBytes) {
		t.Errorf("ed25519.Verify succeeded over a tampered payload's recomputed PAE")
	}

	// (b) the csfs module's own exported validator — the same one that
	// rejects conformance/invalid/evidence--tampered-payload.json —
	// also rejects the tampered file, while the untampered original
	// passes it.
	tamperedErrs, err := validator.ValidateFile(tamperedPath, validator.WithPublicKeys(keys))
	if err != nil {
		t.Fatalf("ValidateFile tampered: %v", err)
	}
	if len(tamperedErrs) == 0 {
		t.Errorf("validator.ValidateFile accepted a tampered envelope")
	}

	origErrs, err := validator.ValidateFile(origCopyPath, validator.WithPublicKeys(keys))
	if err != nil {
		t.Fatalf("ValidateFile original: %v", err)
	}
	if len(origErrs) != 0 {
		t.Errorf("validator.ValidateFile rejected the untampered envelope: %+v", origErrs)
	}
}
