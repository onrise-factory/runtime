package ledger

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/onrise-factory/runtime/internal/core"
)

// dssePayloadType is the DSSE envelope's payloadType for an in-toto
// Statement.
const dssePayloadType = "application/vnd.in-toto+json"

// Envelope is a DSSE envelope carrying a signed Statement.
type Envelope struct {
	PayloadType string      `json:"payloadType"`
	Payload     string      `json:"payload"`
	Signatures  []Signature `json:"signatures"`
}

// Signature is one entry of an Envelope's signatures array.
type Signature struct {
	KeyID string `json:"keyid"`
	Sig   string `json:"sig"`
}

// Sign validates stmt against the CSFS evidence schema's $defs/statement,
// then wraps its canonical JSON encoding in a DSSE envelope signed by
// signer. This holds even for a Statement built by hand rather than by
// Build: an invalid Statement is never signed, and signer is never
// called, regardless of how the Statement was produced.
func Sign(ctx context.Context, signer core.Signer, stmt Statement) (Envelope, error) {
	body, err := json.Marshal(stmt)
	if err != nil {
		return Envelope{}, fmt.Errorf("ledger: marshal statement: %w", err)
	}
	if err := validateStatementJSON(body); err != nil {
		return Envelope{}, err
	}

	pae := dssePAE(dssePayloadType, body)
	sig, err := signer.Sign(ctx, pae)
	if err != nil {
		return Envelope{}, fmt.Errorf("ledger: sign: %w", err)
	}
	keyID, _, err := signer.KeyID(ctx)
	if err != nil {
		return Envelope{}, fmt.Errorf("ledger: get key id: %w", err)
	}

	return Envelope{
		PayloadType: dssePayloadType,
		Payload:     base64.StdEncoding.EncodeToString(body),
		Signatures: []Signature{{
			KeyID: keyID,
			Sig:   base64.StdEncoding.EncodeToString(sig),
		}},
	}, nil
}

// dssePAE computes DSSE's Pre-Authentication Encoding of a payload
// (https://github.com/secure-systems-lab/dsse#signature-definition),
// byte-identical to the csfs module's own validator/dsse.go: "DSSEv1
// <len(payloadType)> <payloadType> <len(body)> <body>", every length a
// decimal byte count.
func dssePAE(payloadType string, body []byte) []byte {
	prefix := "DSSEv1 " + strconv.Itoa(len(payloadType)) + " " + payloadType + " " + strconv.Itoa(len(body)) + " "
	out := make([]byte, 0, len(prefix)+len(body))
	out = append(out, prefix...)
	out = append(out, body...)
	return out
}
