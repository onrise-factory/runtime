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
	"path/filepath"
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

// loadOrCreateKey ensures a key file exists under keyDir (creating it
// at 0700 if absent) and returns the loaded private key. displayPath is
// the canonical, symlink-resolved key path used in error messages and
// log lines; it never affects which file is actually opened — every
// file operation after keyDir is confirmed goes through an *os.Root
// opened on keyDir, so a key name cannot be swapped for a symlink
// pointing elsewhere between a check and its use. It never overwrites a
// file that already exists at keyPath.
func loadOrCreateKey(keyDir, displayPath string, logger *log.Logger, ownerCheck OwnerCheckFunc) (ed25519.PrivateKey, error) {
	displayDir := filepath.Dir(displayPath)

	dirInfo, err := os.Stat(keyDir)
	switch {
	case err == nil:
		if merr := checkMode(dirInfo.Mode(), displayDir, "directory", 0o700); merr != nil {
			return nil, merr
		}
	case errors.Is(err, fs.ErrNotExist):
		if merr := os.MkdirAll(keyDir, 0o700); merr != nil {
			return nil, fmt.Errorf("signer: create key directory %s: %w", keyDir, merr)
		}
	default:
		return nil, fmt.Errorf("signer: stat key directory %s: %w", keyDir, err)
	}

	root, err := os.OpenRoot(keyDir)
	if err != nil {
		return nil, fmt.Errorf("signer: open key directory %s: %w", keyDir, err)
	}
	defer func() { _ = root.Close() }()

	f, created, err := claimOrOpen(root, keyFileName, displayPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("signer: stat %s: %w", displayPath, err)
	}
	if merr := checkMode(info.Mode(), displayPath, "file", 0o600); merr != nil {
		return nil, merr
	}
	if oerr := checkOwner(f, displayPath, ownerCheck); oerr != nil {
		return nil, oerr
	}

	data, err := readKeyBytes(f, displayPath)
	if err != nil {
		return nil, err
	}

	priv := ed25519.PrivateKey(data)
	seed := priv.Seed()
	derived := ed25519.NewKeyFromSeed(seed)
	if !bytes.Equal(derived, priv) {
		return nil, &CorruptKeyError{Path: displayPath, Reason: "public key does not match seed"}
	}

	if created {
		logger.Printf("signer: generating new key at %s", displayPath)
	} else {
		logger.Printf("signer: loaded existing key at %s", displayPath)
	}

	return priv, nil
}

// claimOrOpen generates a candidate key, then tries to claim name
// (within root) with an exclusive create. The winner writes its
// candidate and returns created=true. The loser discards its candidate
// (zeroing it first, since it is never written anywhere) and opens the
// file the winner created instead, returning created=false.
func claimOrOpen(root *os.Root, name, displayPath string) (*os.File, bool, error) {
	_, candidate, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, false, fmt.Errorf("signer: generate key: %w", err)
	}

	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	switch {
	case err == nil:
		if werr := writeKeyFile(root, f, name, displayPath, candidate); werr != nil {
			zeroBytes(candidate)
			_ = f.Close()
			return nil, false, werr
		}
		zeroBytes(candidate)
		if cerr := f.Close(); cerr != nil {
			return nil, false, fmt.Errorf("signer: close %s: %w", displayPath, cerr)
		}
		readFile, oerr := root.Open(name)
		if oerr != nil {
			return nil, false, fmt.Errorf("signer: open %s: %w", displayPath, oerr)
		}
		return readFile, true, nil
	case errors.Is(err, fs.ErrExist):
		zeroBytes(candidate)
		readFile, oerr := root.Open(name)
		if oerr != nil {
			return nil, false, fmt.Errorf("signer: open %s: %w", displayPath, oerr)
		}
		return readFile, false, nil
	default:
		zeroBytes(candidate)
		return nil, false, fmt.Errorf("signer: create %s: %w", displayPath, err)
	}
}

// writeKeyFile writes priv's raw bytes to f in a single Write, syncs and
// checks every error. If anything fails, it removes the file this call
// just created so a random-source or disk failure never leaves an empty
// or partial key file behind.
func writeKeyFile(root *os.Root, f *os.File, name, displayPath string, priv ed25519.PrivateKey) error {
	n, err := f.Write(priv)
	if err != nil {
		removeFailedCreate(root, f, name)
		return fmt.Errorf("signer: write %s: %w", displayPath, err)
	}
	if n != len(priv) {
		removeFailedCreate(root, f, name)
		return fmt.Errorf("signer: write %s: wrote %d of %d bytes", displayPath, n, len(priv))
	}
	if err := f.Sync(); err != nil {
		removeFailedCreate(root, f, name)
		return fmt.Errorf("signer: sync %s: %w", displayPath, err)
	}
	return nil
}

// removeFailedCreate removes name (within root) after this call's own
// write to it failed, but only when the file still there by that name
// is, by os.SameFile, the very file descriptor f this call created: a
// same-user process that replaced it in the meantime is outside the
// threat model this check defends against, and is left alone.
func removeFailedCreate(root *os.Root, f *os.File, name string) {
	info, err := f.Stat()
	if err != nil {
		return
	}
	current, err := root.Lstat(name)
	if err != nil {
		return
	}
	if !os.SameFile(info, current) {
		return
	}
	_ = root.Remove(name)
}

// readKeyBytes reads f fully, retrying a short read (fewer than 64
// bytes) for up to shortReadRetryTimeout to give a concurrent writer
// time to finish. A read longer than 64 bytes is refused at once; a
// read still short after the timeout is refused as corrupt.
func readKeyBytes(f *os.File, displayPath string) ([]byte, error) {
	deadline := time.Now().Add(shortReadRetryTimeout)
	for {
		data, err := readAllFrom(f)
		if err != nil {
			return nil, fmt.Errorf("signer: read %s: %w", displayPath, err)
		}

		switch {
		case len(data) == ed25519.PrivateKeySize:
			return data, nil
		case len(data) > ed25519.PrivateKeySize:
			return nil, &CorruptKeyError{
				Path:   displayPath,
				Reason: fmt.Sprintf("want %d bytes, got %d", ed25519.PrivateKeySize, len(data)),
			}
		case time.Now().After(deadline):
			return nil, &CorruptKeyError{
				Path:   displayPath,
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
