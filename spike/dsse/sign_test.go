package dsse

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"testing"
)

func TestSignSampleIndependentVerifierAccepts(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	envelope, err := SignSample(key)
	if err != nil {
		t.Fatal(err)
	}
	if envelope.PayloadType != "application/vnd.in-toto+json" {
		t.Fatal(envelope.PayloadType)
	}
	payload, _ := base64.StdEncoding.DecodeString(envelope.Payload)
	var statement map[string]any
	if err := json.Unmarshal(payload, &statement); err != nil {
		t.Fatal(err)
	}
	if statement["_type"] != "https://in-toto.io/Statement/v1" || statement["predicateType"] != "https://csfs.dev/evidence/v0.1" {
		t.Fatal(statement)
	}
	digest := sha256.Sum256(pub)
	if envelope.Signatures[0].KeyID != hex.EncodeToString(digest[:]) {
		t.Fatal("key ID")
	}
	if err := VerifySample(context.Background(), &envelope, pub); err != nil {
		t.Fatal(err)
	}
	t.Log("valid: accepted")
}
func TestSignSampleIndependentVerifierRejectsPayloadByte(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	envelope, _ := SignSample(key)
	payload, _ := base64.StdEncoding.DecodeString(envelope.Payload)
	payload[len(payload)-2] = ' '
	envelope.Payload = base64.StdEncoding.EncodeToString(payload)
	if err := VerifySample(context.Background(), &envelope, pub); err == nil {
		t.Fatal("accepted altered payload")
	}
	t.Log("payload-byte: rejected")
}
func TestSignSampleIndependentVerifierRejectsSignature(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	envelope, _ := SignSample(key)
	sig, _ := base64.StdEncoding.DecodeString(envelope.Signatures[0].Sig)
	sig[0] ^= 1
	envelope.Signatures[0].Sig = base64.StdEncoding.EncodeToString(sig)
	if err := VerifySample(context.Background(), &envelope, pub); err == nil {
		t.Fatal("accepted altered signature")
	}
	t.Log("signature: rejected")
}
func TestSignSampleIndependentVerifierRejectsWrongKey(t *testing.T) {
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	wrong, _, _ := ed25519.GenerateKey(rand.Reader)
	envelope, _ := SignSample(key)
	if err := VerifySample(context.Background(), &envelope, wrong); err == nil {
		t.Fatal("accepted wrong key")
	}
	t.Log("wrong-key: rejected")
}
