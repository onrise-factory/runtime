package file

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"time"
)

// keyFileName is the name of the key file under ONRISE_HOME/keys/.
const keyFileName = "ed25519"

// shortReadRetryInterval and shortReadRetryTimeout bound how long
// readKeyBytes waits for a concurrent writer to finish writing the key
// file's 64 bytes before refusing it as corrupt.
const (
	shortReadRetryInterval = 10 * time.Millisecond
	shortReadRetryTimeout  = 2 * time.Second
)

// loadOrCreateKey ensures a key file exists at keyPath (creating keyDir
// if needed) and returns the loaded private key. It never overwrites a
// file that already exists at keyPath.
func loadOrCreateKey(keyDir, keyPath string, logger *log.Logger, _ OwnerCheckFunc) (ed25519.PrivateKey, error) {
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		return nil, fmt.Errorf("signer: create key directory %s: %w", keyDir, err)
	}

	f, created, err := claimOrOpen(keyPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	data, err := readKeyBytes(f, keyPath)
	if err != nil {
		return nil, err
	}

	priv := ed25519.PrivateKey(data)
	seed := priv.Seed()
	derived := ed25519.NewKeyFromSeed(seed)
	if !bytes.Equal(derived, priv) {
		return nil, &CorruptKeyError{Path: keyPath, Reason: "public key does not match seed"}
	}

	if created {
		logger.Printf("signer: generating new key at %s", keyPath)
	} else {
		logger.Printf("signer: loaded existing key at %s", keyPath)
	}

	return priv, nil
}

// claimOrOpen generates a candidate key, then tries to claim keyPath
// with an exclusive create. The winner writes its candidate and returns
// created=true. The loser discards its candidate (zeroing it first,
// since it is never written anywhere) and opens the file the winner
// created instead, returning created=false.
func claimOrOpen(keyPath string) (*os.File, bool, error) {
	_, candidate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, false, fmt.Errorf("signer: generate key: %w", err)
	}

	f, err := os.OpenFile(keyPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	switch {
	case err == nil:
		if werr := writeKeyFile(f, keyPath, candidate); werr != nil {
			zeroBytes(candidate)
			_ = f.Close()
			return nil, false, werr
		}
		zeroBytes(candidate)
		if cerr := f.Close(); cerr != nil {
			return nil, false, fmt.Errorf("signer: close %s: %w", keyPath, cerr)
		}
		readFile, oerr := os.Open(keyPath) //nolint:gosec // keyPath is the caller-configured, non-attacker-controlled key file path
		if oerr != nil {
			return nil, false, fmt.Errorf("signer: open %s: %w", keyPath, oerr)
		}
		return readFile, true, nil
	case errors.Is(err, fs.ErrExist):
		zeroBytes(candidate)
		readFile, oerr := os.Open(keyPath) //nolint:gosec // keyPath is the caller-configured, non-attacker-controlled key file path
		if oerr != nil {
			return nil, false, fmt.Errorf("signer: open %s: %w", keyPath, oerr)
		}
		return readFile, false, nil
	default:
		zeroBytes(candidate)
		return nil, false, fmt.Errorf("signer: create %s: %w", keyPath, err)
	}
}

// writeKeyFile writes priv's raw bytes to f in a single Write, syncs and
// checks every error. If anything fails, it removes the file this call
// just created so a random-source or disk failure never leaves an empty
// or partial key file behind.
func writeKeyFile(f *os.File, keyPath string, priv ed25519.PrivateKey) error {
	n, err := f.Write(priv)
	if err != nil {
		removeFailedCreate(keyPath)
		return fmt.Errorf("signer: write %s: %w", keyPath, err)
	}
	if n != len(priv) {
		removeFailedCreate(keyPath)
		return fmt.Errorf("signer: write %s: wrote %d of %d bytes", keyPath, n, len(priv))
	}
	if err := f.Sync(); err != nil {
		removeFailedCreate(keyPath)
		return fmt.Errorf("signer: sync %s: %w", keyPath, err)
	}
	return nil
}

// removeFailedCreate removes keyPath after this call's own write failed.
// It is only ever called right after this call's claimOrOpen won the
// O_EXCL race, so the file it removes is the one this call just created.
func removeFailedCreate(keyPath string) {
	_ = os.Remove(keyPath)
}

// readKeyBytes reads f fully, retrying a short read (fewer than 64
// bytes) for up to shortReadRetryTimeout to give a concurrent writer
// time to finish. A read longer than 64 bytes is refused at once; a
// read still short after the timeout is refused as corrupt.
func readKeyBytes(f *os.File, keyPath string) ([]byte, error) {
	deadline := time.Now().Add(shortReadRetryTimeout)
	for {
		data, err := readAllFrom(f)
		if err != nil {
			return nil, fmt.Errorf("signer: read %s: %w", keyPath, err)
		}

		switch {
		case len(data) == ed25519.PrivateKeySize:
			return data, nil
		case len(data) > ed25519.PrivateKeySize:
			return nil, &CorruptKeyError{
				Path:   keyPath,
				Reason: fmt.Sprintf("want %d bytes, got %d", ed25519.PrivateKeySize, len(data)),
			}
		case time.Now().After(deadline):
			return nil, &CorruptKeyError{
				Path:   keyPath,
				Reason: fmt.Sprintf("want %d bytes, got %d", ed25519.PrivateKeySize, len(data)),
			}
		default:
			time.Sleep(shortReadRetryInterval)
		}
	}
}

// readAllFrom reads f from the start, so it can be called more than
// once against the same open file descriptor.
func readAllFrom(f *os.File) ([]byte, error) {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(f)
}

// zeroBytes overwrites b's contents with zeros before it is dropped, so
// a discarded candidate private key never lingers in memory uncleared.
func zeroBytes(b []byte) {
	for i := range b {
		b[i] = 0
	}
}
