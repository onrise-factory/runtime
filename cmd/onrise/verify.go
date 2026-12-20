package main

import (
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/onrise-factory/runtime/internal/ledger"
)

// runVerify implements "onrise verify <file> --key <path> [--commit
// <sha>]". rest is args[1:], i.e. whatever followed "verify". It reads
// file and the key file itself (never leaving that to ledger.Verify),
// hex-decodes the key, and maps ledger.Verify's result to the CLI's
// exit-code table: 0 and "valid"/"keyid: <hex>" for a valid record, 1
// and "invalid: <reason>" for one of the four named rejection reasons,
// 2 for everything else (bad flags, an unreadable file, bad hex, or a
// malformed envelope).
func runVerify(stdout, stderr io.Writer, rest []string) int {
	file, keyPath, commit, ok := parseVerifyArgs(rest)
	if !ok {
		_, _ = fmt.Fprint(stderr, usage)
		return 2
	}

	envelopeData, err := os.ReadFile(file) //nolint:gosec // file is a CLI-supplied path, the same trust level as every other onrise subcommand's file arguments
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onrise: %s: %v\n", file, err)
		return 2
	}
	keyData, err := os.ReadFile(keyPath) //nolint:gosec // see above
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onrise: %s: %v\n", keyPath, err)
		return 2
	}
	pub, err := hex.DecodeString(strings.TrimSpace(string(keyData)))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "onrise: %s: %v\n", keyPath, err)
		return 2
	}

	keyID, verr := ledger.Verify(envelopeData, pub, commit)
	if verr == nil {
		_, _ = fmt.Fprintf(stdout, "valid\nkeyid: %s\n", keyID)
		return 0
	}

	var ve *ledger.VerifyError
	if errors.As(verr, &ve) {
		_, _ = fmt.Fprintf(stdout, "invalid: %s\n", ve.Reason)
		return 1
	}

	_, _ = fmt.Fprintln(stderr, verr.Error())
	return 2
}

// parseVerifyArgs parses rest as "<file> --key <path> [--commit <sha>]",
// in any order relative to the positional file argument, following
// key.go's own flag-parsing shape (no flag package, a small manual
// switch). ok is false if file or --key is missing, --key or --commit
// has no following value, or an unrecognized flag appears.
func parseVerifyArgs(rest []string) (file, keyPath, commit string, ok bool) {
	for i := 0; i < len(rest); i++ {
		switch rest[i] {
		case "--key":
			if i+1 >= len(rest) {
				return "", "", "", false
			}
			keyPath = rest[i+1]
			i++
		case "--commit":
			if i+1 >= len(rest) {
				return "", "", "", false
			}
			commit = rest[i+1]
			i++
		default:
			if len(rest[i]) > 0 && rest[i][0] == '-' {
				return "", "", "", false
			}
			if file != "" {
				return "", "", "", false
			}
			file = rest[i]
		}
	}
	if file == "" || keyPath == "" {
		return "", "", "", false
	}
	return file, keyPath, commit, true
}
