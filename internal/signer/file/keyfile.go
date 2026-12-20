package file

import (
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"log"
	"os"
)

// keyFileName is the name of the key file under ONRISE_HOME/keys/.
const keyFileName = "ed25519"

// loadOrCreateKey ensures a key file exists at keyPath (creating keyDir
// if needed) and returns the loaded private key.
func loadOrCreateKey(keyDir, keyPath string, logger *log.Logger, _ OwnerCheckFunc) (ed25519.PrivateKey, error) {
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		return nil, fmt.Errorf("signer: create key directory %s: %w", keyDir, err)
	}

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("signer: generate key: %w", err)
	}

	f, err := os.OpenFile(keyPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err == nil {
		defer func() { _ = f.Close() }()
		if _, werr := f.Write(priv); werr != nil {
			return nil, fmt.Errorf("signer: write %s: %w", keyPath, werr)
		}
		logger.Printf("signer: generating new key at %s", keyPath)
		return priv, nil
	}

	data, rerr := os.ReadFile(keyPath)
	if rerr != nil {
		return nil, fmt.Errorf("signer: read %s: %w", keyPath, rerr)
	}
	logger.Printf("signer: loaded existing key at %s", keyPath)
	return ed25519.PrivateKey(data), nil
}
