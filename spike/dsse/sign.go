package dsse

import (
	"context"
	"crypto"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"

	external "github.com/secure-systems-lab/go-securesystemslib/dsse"
)

const payloadType = "application/vnd.in-toto+json"
const statement = `{"_type":"https://in-toto.io/Statement/v1","predicateType":"https://csfs.dev/evidence/v0.1","subject":[],"predicate":{}}`

func SignSample(key ed25519.PrivateKey) (external.Envelope, error) {
	if len(key) != ed25519.PrivateKeySize {
		return external.Envelope{}, errors.New("invalid Ed25519 private key")
	}
	pub := key.Public().(ed25519.PublicKey)
	digest := sha256.Sum256(pub)
	data := []byte(statement)
	pae := []byte("DSSEv1 " + strconv.Itoa(len(payloadType)) + " " + payloadType + " " + strconv.Itoa(len(data)) + " ")
	pae = append(pae, data...)
	return external.Envelope{PayloadType: payloadType, Payload: base64.StdEncoding.EncodeToString(data), Signatures: []external.Signature{{KeyID: hex.EncodeToString(digest[:]), Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(key, pae))}}}, nil
}

type edVerifier struct{ pub ed25519.PublicKey }

func (v edVerifier) Public() crypto.PublicKey { return v.pub }
func (v edVerifier) KeyID() (string, error) {
	digest := sha256.Sum256(v.pub)
	return hex.EncodeToString(digest[:]), nil
}
func (v edVerifier) Verify(_ context.Context, data, sig []byte) error {
	if !ed25519.Verify(v.pub, data, sig) {
		return fmt.Errorf("Ed25519 signature rejected")
	}
	return nil
}

func VerifySample(ctx context.Context, envelope *external.Envelope, pub ed25519.PublicKey) error {
	if len(pub) != ed25519.PublicKeySize {
		return errors.New("invalid Ed25519 public key")
	}
	verifier, err := external.NewEnvelopeVerifier(edVerifier{pub})
	if err != nil {
		return err
	}
	_, err = verifier.Verify(ctx, envelope)
	return err
}
