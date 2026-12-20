package ledger

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

// VerifyReasonBadSignature, VerifyReasonSchemaInvalid,
// VerifyReasonUnknownKeyID and VerifyReasonCommitMismatch are the four
// distinct values VerifyError.Reason takes. Verify checks them in this
// order (key ID, then signature, then schema, then commit), so a given
// envelope fails for exactly one, deterministically picked reason.
const (
	VerifyReasonBadSignature   = "bad signature"
	VerifyReasonSchemaInvalid  = "schema invalid"
	VerifyReasonUnknownKeyID   = "unknown key id"
	VerifyReasonCommitMismatch = "commit mismatch"
)

// VerifyError reports that Verify decoded an envelope but rejected it:
// Reason is one of the VerifyReason* constants above. Err, when non-nil,
// carries the underlying schema-validation failure for
// VerifyReasonSchemaInvalid; it is nil for the other three reasons, which
// carry no further detail beyond Reason itself.
type VerifyError struct {
	Reason string
	Err    error
}

// Error returns "ledger: verify: <reason>[: <underlying error>]".
func (e *VerifyError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("ledger: verify: %s: %v", e.Reason, e.Err)
	}
	return fmt.Sprintf("ledger: verify: %s", e.Reason)
}

// Unwrap returns the underlying schema-validation error, if any.
func (e *VerifyError) Unwrap() error { return e.Err }

// Verify decodes envelopeJSON as a DSSE Envelope, derives a key ID from
// pubKey (hex SHA-256 of the raw public key, matching
// internal/signer/file.Signer.KeyID) and checks it against the
// envelope's own signature keyid, recomputes the DSSE Pre-Authentication
// Encoding and checks the Ed25519 signature, then validates the decoded
// payload against the CSFS $defs/statement schema. When wantCommit is
// non-empty, it also checks subject[0].digest.gitCommit against it
// case-insensitively. It makes no network call and opens no file: every
// input is bytes the caller already holds.
//
// On success it returns the derived key ID and a nil error. A rejection
// for one of the four distinct reasons above returns a *VerifyError; any
// other error (malformed envelope or payload JSON, a public key of the
// wrong length) is a plain error, signaling a usage or environment
// problem rather than an invalid-but-well-formed record.
func Verify(envelopeJSON []byte, pubKey []byte, wantCommit string) (keyID string, err error) {
	if len(pubKey) != ed25519.PublicKeySize {
		return "", fmt.Errorf("ledger: verify: public key must be %d bytes, got %d", ed25519.PublicKeySize, len(pubKey))
	}

	var env Envelope
	if err := json.Unmarshal(envelopeJSON, &env); err != nil {
		return "", fmt.Errorf("ledger: verify: unmarshal envelope: %w", err)
	}
	if len(env.Signatures) != 1 {
		return "", fmt.Errorf("ledger: verify: envelope has %d signatures, want 1", len(env.Signatures))
	}

	sum := sha256.Sum256(pubKey)
	keyID = hex.EncodeToString(sum[:])
	if keyID != env.Signatures[0].KeyID {
		return "", &VerifyError{Reason: VerifyReasonUnknownKeyID}
	}

	payload, err := base64.StdEncoding.DecodeString(env.Payload)
	if err != nil {
		return "", fmt.Errorf("ledger: verify: decode payload: %w", err)
	}
	sig, err := base64.StdEncoding.DecodeString(env.Signatures[0].Sig)
	if err != nil {
		return "", fmt.Errorf("ledger: verify: decode signature: %w", err)
	}

	pae := dssePAE(env.PayloadType, payload)
	if !ed25519.Verify(pubKey, pae, sig) {
		return "", &VerifyError{Reason: VerifyReasonBadSignature}
	}

	if err := ValidateStatementJSON(payload); err != nil {
		return "", &VerifyError{Reason: VerifyReasonSchemaInvalid, Err: err}
	}

	if wantCommit != "" {
		var stmt Statement
		if err := json.Unmarshal(payload, &stmt); err != nil {
			return "", fmt.Errorf("ledger: verify: unmarshal statement: %w", err)
		}
		if len(stmt.Subject) == 0 || !strings.EqualFold(stmt.Subject[0].Digest.GitCommit, wantCommit) {
			return "", &VerifyError{Reason: VerifyReasonCommitMismatch}
		}
	}

	return keyID, nil
}
