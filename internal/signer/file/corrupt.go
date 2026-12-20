package file

import "fmt"

// CorruptKeyError reports a key file whose contents are not a valid
// 64-byte Ed25519 private key. Reason never contains key bytes, only a
// description such as a byte count or "public key does not match seed".
type CorruptKeyError struct {
	Path   string
	Reason string
}

// Error returns "signer: key file <path> is corrupt: <reason>".
func (e *CorruptKeyError) Error() string {
	return fmt.Sprintf("signer: key file %s is corrupt: %s", e.Path, e.Reason)
}
