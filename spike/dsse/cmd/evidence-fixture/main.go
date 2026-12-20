// Command evidence-fixture writes a minimal, schema-shaped, signed DSSE
// envelope and its matching public key to --out-dir, in the same
// envelope.json/public-key.hex shape dsse-demo --out-dir already
// produces, so CI can check a record in this task's own file shape with
// the independent dsse-demo --verify tool (P0-09), without spike/dsse
// importing internal/ledger (see design.md "No new dependency").
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

// payloadType is the DSSE envelope's payloadType for an in-toto
// Statement, matching internal/ledger's own dssePayloadType.
const payloadType = "application/vnd.in-toto+json"

// fixedStatement is a minimal in-toto v1 Statement that satisfies the
// CSFS evidence-0.1 schema's $defs/statement: a fixed test commit, no
// real run, agent or approver identity. It never changes between runs,
// so only the signing key (generated fresh below, never committed) and
// the resulting signature vary.
const fixedStatement = `{"_type":"https://in-toto.io/Statement/v1","subject":[{"name":"change","digest":{"gitCommit":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}],"predicateType":"https://csfs.dev/evidence/v0.1","predicate":{"factory":{"name":"evidence-fixture","csfsVersion":"0.1"},"run":{"id":"ci-fixture-run","startedAt":"2026-01-01T00:00:00.000Z","endedAt":"2026-01-01T00:05:00.000Z"},"agent":{"name":"evidence-fixture","role":"implement","model":"fixture"},"stage":"implement","approvals":[],"checks":[],"cost":{"inputTokens":0,"outputTokens":0,"retries":0},"changeRefs":{"commit":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","repository":{"owner":"onrise-factory","name":"runtime"}}}}`

// dssePAE computes DSSE's Pre-Authentication Encoding, byte-identical to
// spike/dsse's own SignSample and internal/ledger's dssePAE.
func dssePAE(payloadType string, body []byte) []byte {
	prefix := "DSSEv1 " + strconv.Itoa(len(payloadType)) + " " + payloadType + " " + strconv.Itoa(len(body)) + " "
	out := make([]byte, 0, len(prefix)+len(body))
	out = append(out, prefix...)
	out = append(out, body...)
	return out
}

// envelope mirrors go-securesystemslib/dsse's own Envelope/Signature
// JSON shape, duplicated here (rather than imported) so this fixture's
// only dependency is the stdlib.
type envelope struct {
	PayloadType string      `json:"payloadType"`
	Payload     string      `json:"payload"`
	Signatures  []signature `json:"signatures"`
}

type signature struct {
	KeyID string `json:"keyid"`
	Sig   string `json:"sig"`
}

func main() { os.Exit(run()) }

func run() int {
	outDir := flag.String("out-dir", "", "output directory")
	flag.Parse()
	if *outDir == "" {
		fmt.Fprintln(os.Stderr, "evidence-fixture: --out-dir is required")
		return 2
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}

	body := []byte(fixedStatement)
	sig := ed25519.Sign(priv, dssePAE(payloadType, body))
	keyIDSum := sha256.Sum256(pub)
	keyID := hex.EncodeToString(keyIDSum[:])

	env := envelope{
		PayloadType: payloadType,
		Payload:     base64.StdEncoding.EncodeToString(body),
		Signatures:  []signature{{KeyID: keyID, Sig: base64.StdEncoding.EncodeToString(sig)}},
	}
	data, err := json.Marshal(env)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}

	if err := os.MkdirAll(*outDir, 0o700); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if err := os.WriteFile(filepath.Join(*outDir, "envelope.json"), append(data, '\n'), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if err := os.WriteFile(filepath.Join(*outDir, "public-key.hex"), []byte(hex.EncodeToString(pub)+"\n"), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	return 0
}
