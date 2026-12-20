package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/onrise-factory/runtime/internal/signer/file"
)

// keyPublicOutput is the --json shape for "onrise key public": field
// order fixed by encoding/json's struct-tag declaration order.
type keyPublicOutput struct {
	PublicKey string `json:"publicKey"`
	KeyID     string `json:"keyId"`
}

// runKeyPublic implements "onrise key public" and "onrise key public
// --json". rest is args[2:], i.e. whatever followed "key public".
func runKeyPublic(stdout, stderr io.Writer, rest []string) int {
	var jsonOut bool
	switch {
	case len(rest) == 0:
		jsonOut = false
	case len(rest) == 1 && rest[0] == "--json":
		jsonOut = true
	default:
		_, _ = fmt.Fprint(stderr, usage)
		return 2
	}

	if code, bad := checkExecutorSandbox(stderr); bad {
		return code
	}

	signer, err := file.New()
	if err != nil {
		return reportKeyError(stderr, err)
	}

	keyID, pub, err := signer.KeyID(context.Background())
	if err != nil {
		return reportKeyError(stderr, err)
	}

	if jsonOut {
		data, merr := json.Marshal(keyPublicOutput{PublicKey: hex.EncodeToString(pub), KeyID: keyID})
		if merr != nil {
			return 1
		}
		if _, werr := fmt.Fprintf(stdout, "%s\n", data); werr != nil {
			return 1
		}
		return 0
	}

	if _, werr := fmt.Fprintf(stdout, "public key: %s\nkey id: %s\n", hex.EncodeToString(pub), keyID); werr != nil {
		return 1
	}
	return 0
}

// reportKeyError writes err to stderr and maps it to the shared CLI
// exit-code table: 1 for a corrupt existing key file, 2 for every
// other refusal (environment not ready: wide permissions, wrong
// owner, a forbidden path, or a missing/unusable home directory).
func reportKeyError(stderr io.Writer, err error) int {
	_, _ = fmt.Fprintln(stderr, err.Error())

	var corrupt *file.CorruptKeyError
	if errors.As(err, &corrupt) {
		return 1
	}
	return 2
}
