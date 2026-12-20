package ledger

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// ErrExists is returned by Writer.Write when a record already exists at
// the target <seq>.dsse.json path. It wraps fs.ErrExist so
// errors.Is(err, fs.ErrExist) reports true.
var ErrExists = fmt.Errorf("ledger: evidence record already written for this seq: %w", fs.ErrExist)

// ErrInvalidRunID is returned by Writer.Write when runID is not a single,
// safe path component.
var ErrInvalidRunID = errors.New("ledger: run ID is not a valid single path component")

// Writer writes evidence envelopes append-only under
// ONRISE_HOME/evidence/<run>/<seq>.dsse.json.
type Writer struct {
	home      string
	writeHook func() error
	closeHook func() error
}

// writerConfig holds NewWriter's configuration, built up by
// WriterOption functions.
type writerConfig struct {
	home      string
	writeHook func() error
	closeHook func() error
}

// WriterOption configures NewWriter.
type WriterOption func(*writerConfig)

// WithHome overrides ONRISE_HOME resolution; when set, NewWriter never
// reads the ONRISE_HOME env var or os.UserHomeDir. Tests use this
// instead of t.Setenv so they can run without mutating process-wide
// state.
func WithHome(dir string) WriterOption {
	return func(c *writerConfig) { c.home = dir }
}

// WithWriteHook installs hook, called with no arguments immediately
// before Write writes an envelope's bytes to the file it just created,
// after the create but before any byte is written. A non-nil return
// simulates a write failure: Write returns that error (wrapped) and
// removes the file it just created, through the same identity-guarded
// cleanup a real write failure uses. Tests use this to simulate a write
// failure, which cannot otherwise be forced on a real file descriptor
// from outside the package. Default: nil (no hook; every Write attempts
// its real write).
func WithWriteHook(hook func() error) WriterOption {
	return func(c *writerConfig) { c.writeHook = hook }
}

// WithCloseHook installs hook, called with no arguments immediately
// before Write closes the file it just wrote, after the data has been
// fully written and synced. A non-nil return simulates a close failure:
// Write returns that error (wrapped) and removes the file it just
// created, through the same identity-guarded cleanup a real close
// failure uses. The real Close still runs, so the descriptor is never
// leaked. Default: nil (no hook; every Write closes normally).
func WithCloseHook(hook func() error) WriterOption {
	return func(c *writerConfig) { c.closeHook = hook }
}

// NewWriter resolves ONRISE_HOME with the same precedence
// internal/signer/file's resolveHome uses: WithHome override, then
// $ONRISE_HOME, then "<os.UserHomeDir()>/.onrise".
func NewWriter(opts ...WriterOption) (*Writer, error) {
	cfg := &writerConfig{}
	for _, opt := range opts {
		opt(cfg)
	}
	home, err := resolveHome(cfg.home)
	if err != nil {
		return nil, err
	}
	return &Writer{home: home, writeHook: cfg.writeHook, closeHook: cfg.closeHook}, nil
}

// validateRunID reports whether runID is safe to use as a single path
// component directly under the evidence directory: non-empty, not "."
// or "..", and free of path separators and NUL. Writer additionally
// confines every filesystem access through *os.Root (see Write), so
// even a runID that somehow passed this check could not escape
// ONRISE_HOME/evidence via a symlink; this check exists to give a clear,
// named error instead of relying on that defense alone.
func validateRunID(runID string) error {
	switch {
	case runID == "":
		return fmt.Errorf("%w: empty", ErrInvalidRunID)
	case runID == ".", runID == "..":
		return fmt.Errorf("%w: %q", ErrInvalidRunID, runID)
	case strings.ContainsAny(runID, "/\\\x00"):
		return fmt.Errorf("%w: %q contains a path separator or NUL byte", ErrInvalidRunID, runID)
	default:
		return nil
	}
}

// Write writes env to
// <ONRISE_HOME>/evidence/<runID>/<seq>.dsse.json, refusing to overwrite
// a file that already exists at that path (os.O_EXCL guarantees this at
// the syscall level, so a conflicting call never truncates or alters
// the existing file), and returns the hex SHA-256 digest of the exact
// bytes written — the value a later record's Input.Supersedes should
// carry if it corrects this one.
//
// Every path component below ONRISE_HOME is resolved through *os.Root,
// confined to the directory it was opened on: a runID of "../x" or
// containing a separator is already refused by validateRunID, and a
// pre-existing symlink at either "evidence" or "evidence/<runID>" is
// refused by the Root methods themselves (they do not follow a symlink
// that would leave the directory they were opened on), so neither case
// can redirect the write outside ONRISE_HOME/evidence/<runID>.
func (w *Writer) Write(runID string, seq int, env Envelope) (digestHex string, err error) {
	if err := validateRunID(runID); err != nil {
		return "", err
	}

	data, err := json.Marshal(env)
	if err != nil {
		return "", fmt.Errorf("ledger: marshal envelope: %w", err)
	}

	if err := os.MkdirAll(w.home, 0o700); err != nil {
		return "", fmt.Errorf("ledger: create ONRISE_HOME %s: %w", w.home, err)
	}
	homeRoot, err := os.OpenRoot(w.home)
	if err != nil {
		return "", fmt.Errorf("ledger: open ONRISE_HOME %s: %w", w.home, err)
	}
	defer func() { _ = homeRoot.Close() }()

	evidenceRoot, err := openOrCreateConfinedDir(homeRoot, "evidence")
	if err != nil {
		return "", err
	}
	defer func() { _ = evidenceRoot.Close() }()

	runRoot, err := openOrCreateConfinedDir(evidenceRoot, runID)
	if err != nil {
		return "", err
	}
	defer func() { _ = runRoot.Close() }()

	return w.writeConfined(runRoot, seq, data)
}

// openOrCreateConfinedDir resolves name as a subdirectory of root,
// refusing it if it exists but is a symlink (which an *os.Root method
// would otherwise either refuse outright, if it points outside root, or
// silently follow, if it happens to point to another directory still
// inside root — this check closes that second case too), creating it
// at 0700 if it does not exist yet, and returns a new *os.Root confined
// to it.
func openOrCreateConfinedDir(root *os.Root, name string) (*os.Root, error) {
	info, err := root.Lstat(name)
	switch {
	case err == nil:
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("ledger: %s is a symlink under %s, refusing to use it as an evidence directory", name, root.Name())
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("ledger: %s under %s is not a directory", name, root.Name())
		}
	case errors.Is(err, fs.ErrNotExist):
		if merr := root.Mkdir(name, 0o700); merr != nil && !errors.Is(merr, fs.ErrExist) {
			return nil, fmt.Errorf("ledger: create %s under %s: %w", name, root.Name(), merr)
		}
	default:
		return nil, fmt.Errorf("ledger: lstat %s under %s: %w", name, root.Name(), err)
	}

	sub, err := root.OpenRoot(name)
	if err != nil {
		return nil, fmt.Errorf("ledger: open %s under %s: %w", name, root.Name(), err)
	}
	return sub, nil
}

// writeConfined creates "<seq>.dsse.json" within runRoot and writes data
// to it. Any failure after the create — the injected writeHook, the real
// write, sync or close — removes the file this call just created
// (identity-guarded: removeConfinedOnFailure only removes it if nothing
// else has replaced it in the meantime) and returns a wrapped error, so
// a retry of the same seq is never blocked by a partial file and no
// close error is swallowed.
func (w *Writer) writeConfined(runRoot *os.Root, seq int, data []byte) (string, error) {
	name := fmt.Sprintf("%d.dsse.json", seq)
	f, err := runRoot.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return "", fmt.Errorf("ledger: %s already exists under %s: %w", name, runRoot.Name(), ErrExists)
		}
		return "", fmt.Errorf("ledger: create %s under %s: %w", name, runRoot.Name(), err)
	}

	info, statErr := f.Stat()
	if statErr != nil {
		_ = f.Close()
		return "", fmt.Errorf("ledger: stat %s: %w", f.Name(), statErr)
	}

	if w.writeHook != nil {
		if herr := w.writeHook(); herr != nil {
			_ = f.Close()
			removeConfinedOnFailure(runRoot, info, name)
			return "", fmt.Errorf("ledger: write %s: %w", f.Name(), herr)
		}
	}

	if n, werr := f.Write(data); werr != nil {
		_ = f.Close()
		removeConfinedOnFailure(runRoot, info, name)
		return "", fmt.Errorf("ledger: write %s: %w", f.Name(), werr)
	} else if n != len(data) {
		_ = f.Close()
		removeConfinedOnFailure(runRoot, info, name)
		return "", fmt.Errorf("ledger: write %s: wrote %d of %d bytes", f.Name(), n, len(data))
	}
	if serr := f.Sync(); serr != nil {
		_ = f.Close()
		removeConfinedOnFailure(runRoot, info, name)
		return "", fmt.Errorf("ledger: sync %s: %w", f.Name(), serr)
	}

	if w.closeHook != nil {
		if herr := w.closeHook(); herr != nil {
			_ = f.Close()
			removeConfinedOnFailure(runRoot, info, name)
			return "", fmt.Errorf("ledger: close %s: %w", f.Name(), herr)
		}
	}
	if cerr := f.Close(); cerr != nil {
		removeConfinedOnFailure(runRoot, info, name)
		return "", fmt.Errorf("ledger: close %s: %w", f.Name(), cerr)
	}

	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// removeConfinedOnFailure removes name (within root) after a write,
// sync or close on it failed, but only when the file still there by
// that name is, by os.SameFile, the one info describes (the file this
// call created, stat'd right after creation): a same-user process that
// replaced it in the meantime is outside the threat model this check
// defends against, and is left alone.
func removeConfinedOnFailure(root *os.Root, info os.FileInfo, name string) {
	current, err := root.Lstat(name)
	if err != nil {
		return
	}
	if !os.SameFile(info, current) {
		return
	}
	_ = root.Remove(name)
}
