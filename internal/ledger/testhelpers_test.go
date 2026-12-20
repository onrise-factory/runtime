package ledger_test

import (
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/onrise-factory/runtime/internal/ledger"
)

// decodeStatementTree base64-decodes env's payload and unmarshals it
// into a generic JSON tree, so a test can assert on the decoded signed
// Statement — what a verifier actually receives — rather than only on
// the Go value Build returned before signing.
func decodeStatementTree(t *testing.T, env ledger.Envelope) map[string]any {
	t.Helper()
	payload, err := base64.StdEncoding.DecodeString(env.Payload)
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	var tree map[string]any
	if err := json.Unmarshal(payload, &tree); err != nil {
		t.Fatalf("unmarshal statement: %v", err)
	}
	return tree
}
