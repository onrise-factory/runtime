package ledger_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"math"
	"strconv"
	"testing"

	"github.com/onrise-factory/runtime/internal/ledger"
)

// fakeSigner is a minimal core.Signer used so these tests do not depend
// on internal/signer/file. It counts calls so a test can assert the
// signer was never reached.
type fakeSigner struct {
	pub        ed25519.PublicKey
	priv       ed25519.PrivateKey
	keyID      string
	keyIDCalls int
	signCalls  int
}

func newFakeSigner(t *testing.T) *fakeSigner {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return &fakeSigner{pub: pub, priv: priv, keyID: "test-key-1"}
}

func (f *fakeSigner) KeyID(context.Context) (string, []byte, error) {
	f.keyIDCalls++
	return f.keyID, f.pub, nil
}

func (f *fakeSigner) Sign(_ context.Context, data []byte) ([]byte, error) {
	f.signCalls++
	return ed25519.Sign(f.priv, data), nil
}

// dssePAE independently recomputes DSSE's Pre-Authentication Encoding,
// so the test does not rely on the package's own implementation to
// verify it.
func dssePAE(payloadType string, body []byte) []byte {
	var buf bytes.Buffer
	buf.WriteString("DSSEv1 ")
	buf.WriteString(strconv.Itoa(len(payloadType)))
	buf.WriteByte(' ')
	buf.WriteString(payloadType)
	buf.WriteByte(' ')
	buf.WriteString(strconv.Itoa(len(body)))
	buf.WriteByte(' ')
	buf.Write(body)
	return buf.Bytes()
}

func TestSign_PAEVerifiesIndependently(t *testing.T) {
	stmt, err := ledger.Build(baseValidInput())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	signer := newFakeSigner(t)

	env, err := ledger.Sign(context.Background(), signer, stmt)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if env.PayloadType != "application/vnd.in-toto+json" {
		t.Errorf("payloadType = %q", env.PayloadType)
	}
	if len(env.Signatures) != 1 {
		t.Fatalf("signatures = %+v", env.Signatures)
	}
	if env.Signatures[0].KeyID != signer.keyID {
		t.Errorf("keyid = %q, want %q", env.Signatures[0].KeyID, signer.keyID)
	}

	payload, err := base64.StdEncoding.DecodeString(env.Payload)
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	pae := dssePAE(env.PayloadType, payload)

	sig, err := base64.StdEncoding.DecodeString(env.Signatures[0].Sig)
	if err != nil {
		t.Fatalf("decode sig: %v", err)
	}
	if !ed25519.Verify(signer.pub, pae, sig) {
		t.Errorf("signature does not verify over the independently recomputed PAE")
	}
}

func TestSign_RejectsNonfiniteFloat_SignerNotCalled(t *testing.T) {
	stmt, err := ledger.Build(baseValidInput())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	nan := math.NaN()
	stmt.Predicate.Cost.USDEstimate = &nan

	signer := newFakeSigner(t)
	_, err = ledger.Sign(context.Background(), signer, stmt)
	if err == nil {
		t.Fatalf("Sign: want error, got nil")
	}
	var ve *ledger.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("Sign: want *ValidationError, got %T: %v", err, err)
	}
	if ve.Pointer != "/predicate/cost/usdEstimate" {
		t.Errorf("Pointer = %q, want /predicate/cost/usdEstimate", ve.Pointer)
	}
	if signer.keyIDCalls != 0 || signer.signCalls != 0 {
		t.Errorf("signer called: keyIDCalls=%d signCalls=%d, want 0, 0", signer.keyIDCalls, signer.signCalls)
	}
}

func TestSign_RejectsInvalidStatement_SignerNotCalled(t *testing.T) {
	signer := newFakeSigner(t)

	_, err := ledger.Sign(context.Background(), signer, ledger.Statement{})
	if err == nil {
		t.Fatalf("Sign: want error, got nil")
	}
	var ve *ledger.ValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("Sign: want *ValidationError, got %T: %v", err, err)
	}
	if signer.keyIDCalls != 0 || signer.signCalls != 0 {
		t.Errorf("signer called: keyIDCalls=%d signCalls=%d, want 0, 0", signer.keyIDCalls, signer.signCalls)
	}
}
