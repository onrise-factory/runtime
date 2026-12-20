package ledger

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	home       string
	writeHook  func() error
	closeHook  func() error
	statHook   func() error
	removeHook func() error
}

// writerConfig holds NewWriter's configuration, built up by
// WriterOption functions.
type writerConfig struct {
	home       string
	writeHook  func() error
	closeHook  func() error
	statHook   func() error
	removeHook func() error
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

// withWriteHook installs hook, called with no arguments immediately
// before Write writes an envelope's bytes to the file it just created,
// after the create but before any byte is written. A non-nil return
// simulates a write failure: Write returns that error and cleans up the
// file it just created, through the same path every write-time failure
// uses. Unexported: only this package's own tests may run a callback
// inside an append-only write; see export_test.go. Default: nil (no
// hook; every Write attempts its real write).
func withWriteHook(hook func() error) WriterOption {
	return func(c *writerConfig) { c.writeHook = hook }
}

// withCloseHook installs hook, called with no arguments immediately
// before Write closes the file it just wrote, after the data has been
// fully written and synced. A non-nil return simulates a close failure,
// cleaned up the same way every write-time failure is. The real Close
// still runs, so the descriptor is never leaked. Unexported: see
// withWriteHook. Default: nil (no hook; every Write closes normally).
func withCloseHook(hook func() error) WriterOption {
	return func(c *writerConfig) { c.closeHook = hook }
}

// withStatHook installs hook, called with no arguments in place of the
// real Stat Write makes on the file it just created. A non-nil return
// simulates a Stat failure: Write never obtains that file's os.FileInfo,
// so cleanup falls back to its no-identity path (see cleanupAfterFailure)
// exactly as it would for a real Stat failure. Unexported: see
// withWriteHook. Default: nil (no hook; every Write makes its real
// Stat call).
func withStatHook(hook func() error) WriterOption {
	return func(c *writerConfig) { c.statHook = hook }
}

// withRemoveHook installs hook, called with no arguments in place of
// the real removal cleanupAfterFailure would otherwise attempt (after
// any identity check already run has passed). A non-nil return
// simulates the cleanup attempt itself failing, which Write must then
// report joined with the failure that triggered it rather than drop.
// Unexported: see withWriteHook. Default: nil (no hook; every cleanup
// removes for real).
func withRemoveHook(hook func() error) WriterOption {
	return func(c *writerConfig) { c.removeHook = hook }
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
	return &Writer{
		home:       home,
		writeHook:  cfg.writeHook,
		closeHook:  cfg.closeHook,
		statHook:   cfg.statHook,
		removeHook: cfg.removeHook,
	}, nil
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

// writeConfined makes "<seq>.dsse.json" within runRoot hold exactly
// data, crash-safely: data is written and fsynced to a temp file first,
// which is then linked into the final name only once it is known
// complete, so a kill at any point before that link can never leave a
// partial file at the final path (see writeViaTempAndLink).
//
// If the final name already holds bytes exactly equal to data, this is
// the ordinary idempotent case: it returns ErrExists without touching
// anything. If it holds different bytes that are not a strict,
// byte-for-byte prefix of data, it is a real, different record and is
// never touched either (ErrExists again) — append-only immutability for
// complete records holds unconditionally, because two distinct complete
// JSON documents can never be a prefix of one another (a complete JSON
// value's own closing bracket rules that out). Only when the existing
// bytes are a strict prefix of data — meaning an earlier attempt to
// write this *exact* record was killed before it completed — is the
// leftover removed so the temp-file-then-link path below can complete
// it, converging to exactly one correct file.
func (w *Writer) writeConfined(runRoot *os.Root, seq int, data []byte) (string, error) {
	name := fmt.Sprintf("%d.dsse.json", seq)

	existing, err := readFileIfExists(runRoot, name)
	if err != nil {
		return "", fmt.Errorf("ledger: read %s under %s: %w", name, runRoot.Name(), err)
	}
	if existing != nil {
		if bytes.Equal(existing, data) {
			return "", fmt.Errorf("ledger: %s already exists under %s: %w", name, runRoot.Name(), ErrExists)
		}
		if len(existing) >= len(data) || !bytes.Equal(existing, data[:len(existing)]) {
			return "", fmt.Errorf("ledger: %s already exists under %s: %w", name, runRoot.Name(), ErrExists)
		}
		if rerr := runRoot.Remove(name); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
			return "", fmt.Errorf("ledger: remove partial leftover %s under %s: %w", name, runRoot.Name(), rerr)
		}
	}

	return w.writeViaTempAndLink(runRoot, name, data)
}

// readFileIfExists reads name's full contents within root, returning
// (nil, nil) if it does not exist.
func readFileIfExists(root *os.Root, name string) ([]byte, error) {
	f, err := root.Open(name)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	return data, nil
}

// randomTempSuffix returns a fresh, unpredictable hex string for use in
// a temp file name, so two concurrent calls can never be given the same
// name, and nothing planted in advance at a fixed, guessable name can
// ever be the file a call opens.
func randomTempSuffix() (string, error) {
	var buf [12]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("ledger: generate random temp file suffix: %w", err)
	}
	return hex.EncodeToString(buf[:]), nil
}

// createUniqueTempFile creates and opens, with O_EXCL, a new file under
// root whose name is derived from finalName plus a fresh random suffix.
// O_EXCL guarantees the returned file is a brand-new inode this call
// alone just created — never an existing file, symlink or hard link
// anything else planted at a fixed, predictable name, and never one a
// concurrent call for the same finalName happens to also be writing
// through. A name collision is retried with a fresh suffix (vanishingly
// unlikely, since each attempt draws a new 96-bit random value), the
// same defensive pattern os.CreateTemp itself uses, up to a generous
// bound.
func createUniqueTempFile(root *os.Root, finalName string) (f *os.File, name string, err error) {
	for attempt := 0; attempt < 10000; attempt++ {
		suffix, serr := randomTempSuffix()
		if serr != nil {
			return nil, "", serr
		}
		candidate := fmt.Sprintf(".%s.tmp.%s", finalName, suffix)
		cf, oerr := root.OpenFile(candidate, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if oerr == nil {
			return cf, candidate, nil
		}
		if !errors.Is(oerr, fs.ErrExist) {
			return nil, "", oerr
		}
	}
	return nil, "", fmt.Errorf("ledger: could not create a unique temp file for %s under %s after many attempts", finalName, root.Name())
}

// writeViaTempAndLink writes data to a freshly created, uniquely named
// temp file within runRoot, fsyncs and closes it, and only then links
// it to finalName. Root.Link fails outright if finalName already
// exists, so finalName can never receive partial content: it either
// gets the complete temp file's bytes in one atomic step, or (on any
// failure before that link, including a simulated one via the
// test-only hooks) it is never created at all. Because every call's
// temp file has its own unique name, no two calls — concurrent or not —
// can ever share the inode their own writes go through, so one call's
// write can never alter bytes another call has already linked into a
// finalName some caller now considers complete.
//
// Invariant: once this call has created the temp file, every failure
// path below either removes it or returns an error that says cleanup
// itself failed too (errors.Join of the original cause and the cleanup
// error) — never one that silently leaves it in place or swallows a
// cleanup failure.
func (w *Writer) writeViaTempAndLink(runRoot *os.Root, finalName string, data []byte) (string, error) {
	f, tmpName, err := createUniqueTempFile(runRoot, finalName)
	if err != nil {
		return "", err
	}

	// info is this file's identity, used by cleanupAfterFailure to
	// guard its removal against a same-name race; it stays nil when
	// Stat itself is the failure, so cleanup for that one case removes
	// by path instead (see cleanupAfterFailure).
	var info os.FileInfo
	fail := func(cause error) (string, error) {
		_ = f.Close()
		if cleanupErr := w.cleanupAfterFailure(runRoot, tmpName, info); cleanupErr != nil {
			return "", errors.Join(cause, fmt.Errorf("ledger: cleanup %s under %s: %w", tmpName, runRoot.Name(), cleanupErr))
		}
		return "", cause
	}

	if w.statHook != nil {
		if herr := w.statHook(); herr != nil {
			return fail(fmt.Errorf("ledger: stat %s under %s: %w", tmpName, runRoot.Name(), herr))
		}
	} else {
		var statErr error
		info, statErr = f.Stat()
		if statErr != nil {
			return fail(fmt.Errorf("ledger: stat %s under %s: %w", tmpName, runRoot.Name(), statErr))
		}
	}

	if w.writeHook != nil {
		if herr := w.writeHook(); herr != nil {
			return fail(fmt.Errorf("ledger: write %s under %s: %w", tmpName, runRoot.Name(), herr))
		}
	}

	if n, werr := f.Write(data); werr != nil {
		return fail(fmt.Errorf("ledger: write %s under %s: %w", tmpName, runRoot.Name(), werr))
	} else if n != len(data) {
		return fail(fmt.Errorf("ledger: write %s under %s: wrote %d of %d bytes", tmpName, runRoot.Name(), n, len(data)))
	}
	if serr := f.Sync(); serr != nil {
		return fail(fmt.Errorf("ledger: sync %s under %s: %w", tmpName, runRoot.Name(), serr))
	}

	if w.closeHook != nil {
		if herr := w.closeHook(); herr != nil {
			return fail(fmt.Errorf("ledger: close %s under %s: %w", tmpName, runRoot.Name(), herr))
		}
	}
	if cerr := f.Close(); cerr != nil {
		return fail(fmt.Errorf("ledger: close %s under %s: %w", tmpName, runRoot.Name(), cerr))
	}

	if lerr := runRoot.Link(tmpName, finalName); lerr != nil {
		var cause error
		if errors.Is(lerr, fs.ErrExist) {
			cause = fmt.Errorf("ledger: %s already exists under %s: %w", finalName, runRoot.Name(), ErrExists)
		} else {
			cause = fmt.Errorf("ledger: link %s to %s under %s: %w", tmpName, finalName, runRoot.Name(), lerr)
		}
		if cleanupErr := w.cleanupAfterFailure(runRoot, tmpName, info); cleanupErr != nil {
			return "", errors.Join(cause, fmt.Errorf("ledger: cleanup %s under %s: %w", tmpName, runRoot.Name(), cleanupErr))
		}
		return "", cause
	}
	if rerr := runRoot.Remove(tmpName); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
		return "", fmt.Errorf("ledger: remove temp file %s under %s after link: %w", tmpName, runRoot.Name(), rerr)
	}

	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// readExisting reads back the bytes Write previously wrote for
// runID/seq, confined by *os.Root the same way Write's own writes are.
// It exists only for Publish's idempotency check (publish.go), to
// confirm a pre-existing file's bytes before treating a second Write
// call's ErrExists as "already done" rather than a real conflict.
func (w *Writer) readExisting(runID string, seq int) ([]byte, error) {
	if err := validateRunID(runID); err != nil {
		return nil, err
	}

	homeRoot, err := os.OpenRoot(w.home)
	if err != nil {
		return nil, fmt.Errorf("ledger: open ONRISE_HOME %s: %w", w.home, err)
	}
	defer func() { _ = homeRoot.Close() }()

	evidenceRoot, err := homeRoot.OpenRoot("evidence")
	if err != nil {
		return nil, fmt.Errorf("ledger: open evidence dir under %s: %w", w.home, err)
	}
	defer func() { _ = evidenceRoot.Close() }()

	runRoot, err := evidenceRoot.OpenRoot(runID)
	if err != nil {
		return nil, fmt.Errorf("ledger: open run dir %s under evidence: %w", runID, err)
	}
	defer func() { _ = runRoot.Close() }()

	f, err := runRoot.Open(fmt.Sprintf("%d.dsse.json", seq))
	if err != nil {
		return nil, fmt.Errorf("ledger: open %d.dsse.json under %s: %w", seq, runID, err)
	}
	defer func() { _ = f.Close() }()

	data, err := io.ReadAll(f)
	if err != nil {
		return nil, fmt.Errorf("ledger: read %d.dsse.json under %s: %w", seq, runID, err)
	}
	return data, nil
}

// cleanupAfterFailure removes name (within root) after a failure on the
// file this call just created, reporting whether removal itself
// succeeded so the caller can report a cleanup failure rather than
// silently swallow it. When info is non-nil, removal is
// identity-guarded: it only removes the entry if it, by os.SameFile, is
// still the file info describes, so a same-user process that replaced
// it in the meantime is left alone. When info is nil (Stat itself
// failed, so no identity was ever obtained), name is removed
// unconditionally by path: O_EXCL guarantees this call alone created
// it, so nothing else should yet hold that name.
func (w *Writer) cleanupAfterFailure(root *os.Root, name string, info os.FileInfo) error {
	if info != nil {
		current, err := root.Lstat(name)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return fmt.Errorf("lstat: %w", err)
		}
		if !os.SameFile(info, current) {
			return nil
		}
	}
	if w.removeHook != nil {
		return w.removeHook()
	}
	if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove: %w", err)
	}
	return nil
}
