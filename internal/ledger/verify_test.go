package ledger_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/onrise-factory/runtime/internal/ledger"
)

// realKeyIDSigner returns a fakeSigner (defined in sign_test.go) whose
// KeyID matches hex(sha256(pub)) — the same convention
// internal/signer/file.Signer uses (spec Assumption 3) — rather than the
// arbitrary string newFakeSigner's own default carries, so Verify's own
// key-ID derivation can be exercised honestly.
func realKeyIDSigner(t *testing.T) *fakeSigner {
	t.Helper()
	s := newFakeSigner(t)
	sum := sha256.Sum256(s.pub)
	s.keyID = hex.EncodeToString(sum[:])
	return s
}

func marshalEnvelope(t *testing.T, env ledger.Envelope) []byte {
	t.Helper()
	data, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	return data
}

func unmarshalEnvelope(t *testing.T, data []byte) ledger.Envelope {
	t.Helper()
	var env ledger.Envelope
	if err := json.Unmarshal(data, &env); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}
	return env
}

func wantVerifyError(t *testing.T, err error, reason string) {
	t.Helper()
	if err == nil {
		t.Fatalf("Verify: want error with reason %q, got nil", reason)
	}
	var ve *ledger.VerifyError
	if !errors.As(err, &ve) {
		t.Fatalf("Verify: want *VerifyError, got %T: %v", err, err)
	}
	if ve.Reason != reason {
		t.Errorf("Reason = %q, want %q", ve.Reason, reason)
	}
}

func TestVerify_TableOfReasons(t *testing.T) {
	signer := realKeyIDSigner(t)
	stmt, err := ledger.Build(baseValidInput())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	env, err := ledger.Sign(context.Background(), signer, stmt)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	validJSON := marshalEnvelope(t, env)

	t.Run("valid envelope and matching key", func(t *testing.T) {
		keyID, err := ledger.Verify(validJSON, signer.pub, "")
		if err != nil {
			t.Fatalf("Verify: unexpected error: %v", err)
		}
		if keyID != signer.keyID {
			t.Errorf("keyID = %q, want %q", keyID, signer.keyID)
		}
	})

	t.Run("flipped payload byte, same key", func(t *testing.T) {
		tampered := unmarshalEnvelope(t, validJSON)
		payload, err := base64.StdEncoding.DecodeString(tampered.Payload)
		if err != nil {
			t.Fatalf("decode payload: %v", err)
		}
		payload[0] ^= 1
		tampered.Payload = base64.StdEncoding.EncodeToString(payload)

		_, err = ledger.Verify(marshalEnvelope(t, tampered), signer.pub, "")
		wantVerifyError(t, err, ledger.VerifyReasonBadSignature)
	})

	t.Run("payload restored, flipped signature byte", func(t *testing.T) {
		tampered := unmarshalEnvelope(t, validJSON)
		sig, err := base64.StdEncoding.DecodeString(tampered.Signatures[0].Sig)
		if err != nil {
			t.Fatalf("decode signature: %v", err)
		}
		sig[0] ^= 1
		tampered.Signatures[0].Sig = base64.StdEncoding.EncodeToString(sig)

		_, err = ledger.Verify(marshalEnvelope(t, tampered), signer.pub, "")
		wantVerifyError(t, err, ledger.VerifyReasonBadSignature)
	})

	t.Run("different public key entirely", func(t *testing.T) {
		wrongPub, _, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatalf("generate key: %v", err)
		}
		_, err = ledger.Verify(validJSON, wrongPub, "")
		wantVerifyError(t, err, ledger.VerifyReasonUnknownKeyID)
	})

	t.Run("payload decodes but fails schema", func(t *testing.T) {
		// Mutate the already-built Statement (strip a required field)
		// and re-sign over the mutated payload directly, bypassing
		// Sign (which would itself reject an invalid Statement before
		// ever calling the signer): the resulting envelope must reach
		// schema validation, not fail signature verification first.
		data, err := json.Marshal(stmt)
		if err != nil {
			t.Fatalf("marshal statement: %v", err)
		}
		var tree map[string]any
		if err := json.Unmarshal(data, &tree); err != nil {
			t.Fatalf("unmarshal statement: %v", err)
		}
		predicate, ok := tree["predicate"].(map[string]any)
		if !ok {
			t.Fatalf("tree[\"predicate\"] is not a JSON object")
		}
		delete(predicate, "stage")
		mutatedPayload, err := json.Marshal(tree)
		if err != nil {
			t.Fatalf("marshal mutated tree: %v", err)
		}

		pae := dssePAE(env.PayloadType, mutatedPayload)
		sig := ed25519.Sign(signer.priv, pae)
		mutatedEnv := ledger.Envelope{
			PayloadType: env.PayloadType,
			Payload:     base64.StdEncoding.EncodeToString(mutatedPayload),
			Signatures:  []ledger.Signature{{KeyID: signer.keyID, Sig: base64.StdEncoding.EncodeToString(sig)}},
		}

		_, err = ledger.Verify(marshalEnvelope(t, mutatedEnv), signer.pub, "")
		wantVerifyError(t, err, ledger.VerifyReasonSchemaInvalid)
	})
}

// TestVerify_CommitMismatchIsADistinctReason proves AC5's fourth, distinct
// reason (spec Assumption 5, owner decision 5A): a --commit value that
// does not match the signed Statement's subject is its own
// VerifyReasonCommitMismatch, separate from a bad signature, an unknown
// key ID or a schema failure, and the comparison is case-insensitive.
func TestVerify_CommitMismatchIsADistinctReason(t *testing.T) {
	signer := realKeyIDSigner(t)
	stmt, err := ledger.Build(baseValidInput())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	env, err := ledger.Sign(context.Background(), signer, stmt)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	validJSON := marshalEnvelope(t, env)

	// baseValidInput's ChangeRefs.Commit is 40 lowercase 'a's.
	const subjectCommit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	t.Run("mismatched commit", func(t *testing.T) {
		const wantCommit = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		_, err := ledger.Verify(validJSON, signer.pub, wantCommit)
		wantVerifyError(t, err, ledger.VerifyReasonCommitMismatch)
	})

	t.Run("matching commit, mixed case", func(t *testing.T) {
		mixedCase := strings.ToUpper(subjectCommit[:20]) + subjectCommit[20:]
		keyID, err := ledger.Verify(validJSON, signer.pub, mixedCase)
		if err != nil {
			t.Fatalf("Verify: unexpected error: %v", err)
		}
		if keyID != signer.keyID {
			t.Errorf("keyID = %q, want %q", keyID, signer.keyID)
		}
	})
}

// failingDialTransport fails every RoundTrip, so a test using it proves
// its code path makes no real network call: any attempt would return
// this transport's own error rather than a real response.
type failingDialTransport struct{}

func (failingDialTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("test: network access is not permitted in this test")
}

// TestVerify_MakesNoNetworkCall proves Verify's own offline claim (AC3,
// design.md "Error taxonomy"): with http.DefaultTransport replaced by one
// that fails any dial, a valid envelope still verifies successfully,
// because Verify never issues an HTTP request or otherwise reaches the
// network.
func TestVerify_MakesNoNetworkCall(t *testing.T) {
	original := http.DefaultTransport
	http.DefaultTransport = failingDialTransport{}
	t.Cleanup(func() { http.DefaultTransport = original })

	signer := realKeyIDSigner(t)
	stmt, err := ledger.Build(baseValidInput())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	env, err := ledger.Sign(context.Background(), signer, stmt)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	keyID, err := ledger.Verify(marshalEnvelope(t, env), signer.pub, "")
	if err != nil {
		t.Fatalf("Verify: unexpected error with network access blocked: %v", err)
	}
	if keyID != signer.keyID {
		t.Errorf("keyID = %q, want %q", keyID, signer.keyID)
	}
}
