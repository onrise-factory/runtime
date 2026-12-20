package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

// TokenByteLength is the number of random bytes (256 bits) crypto/rand
// supplies for a new per-install token.
const TokenByteLength = 32

// tokenHexLength is the length, in ASCII characters, of the token's
// lowercase-hex encoding: encoding/hex emits two characters per byte.
const tokenHexLength = TokenByteLength * 2

// tokenFileName is the file LoadTokenStore's TokenStore reads and
// writes under the resolved ONRISE_HOME directory.
const tokenFileName = "token"

// tokenLockFileName is a persistent, zero-byte lock file that
// serializes token recreation (the only operation that ever writes or
// replaces tokenFileName) across goroutines and across OS processes
// sharing the same ONRISE_HOME. It is held with a kernel advisory
// lock, is never removed, and carries no secret content.
const tokenLockFileName = "token.lock"

// TokenStore is bound to the ONRISE_HOME directory LoadTokenStore
// resolved. Safe for concurrent use by multiple goroutines, and by
// multiple OS processes sharing the same ONRISE_HOME.
type TokenStore struct {
	dir string
}

// LoadTokenStore resolves ONRISE_HOME (WithHome option > $ONRISE_HOME
// env var > ~/.onrise) and ensures that directory exists at mode 0700.
// It does not read or create the token file itself; that happens
// lazily, inside Token, on first use.
func LoadTokenStore(opts ...Option) (*TokenStore, error) {
	o := &options{logger: slog.Default()}
	for _, opt := range opts {
		opt(o)
	}

	dir, err := resolveHome(o.home)
	if err != nil {
		return nil, err
	}
	if err := ensureDir(dir, o.logger); err != nil {
		return nil, err
	}

	return &TokenStore{dir: dir}, nil
}

// Token returns the current per-install token as a non-empty,
// lowercase-hex string. Token always re-reads disk; it never caches a
// value across calls.
//
// The fast path, taken once a valid token file exists, is a single
// plain read: readValidToken checks the file is exactly tokenHexLength
// lowercase-hex characters and returns it immediately, taking no lock.
//
// If readValidToken reports no valid token (file missing, or present
// but not exactly tokenHexLength lowercase-hex characters), Token
// calls s.recreateToken, which performs the lock-guarded recovery
// described in internal/config's design notes.
func (s *TokenStore) Token() (string, error) {
	if tok, ok := readValidToken(s.dir); ok {
		return tok, nil
	}
	return s.recreateToken()
}

// readValidToken opens dir through an *os.Root and reports whether the
// token entry holds a value Token recognizes as valid. It is a thin
// wrapper around readValidTokenInRoot for call sites (the fast path in
// Token) that do not already have a *os.Root open; recreateToken's
// re-verify step, which does, calls readValidTokenInRoot directly to
// avoid a second open. Any error opening dir itself is treated the
// same as "no valid token here" (the lock-guarded recreate path will
// surface a real directory problem on its own OpenRoot call).
func readValidToken(dir string) (string, bool) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", false
	}
	defer func() { _ = root.Close() }()
	return readValidTokenInRoot(root)
}

// swapAfterLstatForTest, when non-nil, runs immediately after
// readValidTokenInRoot's Lstat and before its OpenFile. It exists
// only so a white-box test can inject a filesystem change into that
// exact window — the same window a real concurrent writer could win
// — without needing that race to fire on the test host. Always nil
// outside tests.
var swapAfterLstatForTest func(root *os.Root)

// readValidTokenInRoot reports whether the tokenFileName entry within
// root holds a value Token recognizes as valid: a regular file (never
// a symlink, even one that resolves to a valid token elsewhere — a
// symlinked token entry is always rejected, regardless of where it
// points) at exactly tokenFileExactMode, holding exactly
// tokenHexLength lowercase-hex characters.
//
// Detecting "token is itself a symlink", and making sure the later
// checks and the read describe the one entry Lstat actually saw, are
// two different problems, solved by two different steps:
//
//  1. root.Lstat (which never follows a symlink) runs first, so a
//     "token" that is actually a symlink — to some other, perfectly
//     valid token file, whether inside ONRISE_HOME or outside it — is
//     rejected before any open is attempted.
//  2. Once Lstat has confirmed a regular file, this function opens it
//     exactly once and calls Stat on that one resulting handle. Open
//     is not a no-op here: *os.Root's OpenFile does follow a symlink
//     that resolves inside the root (it refuses only a symlink that
//     is absolute, or that escapes the root; tokenReadFlags' own
//     O_NOFOLLOW does not change this — Root resolves an in-root
//     symlink itself, regardless of flags, whenever the no-follow
//     syscall it always issues reports one). So between steps 1 and
//     2, the entry Lstat approved as a regular file can be replaced
//     — by a concurrent writer, or (as the companion test using the
//     swapAfterLstatForTest seam above proves deterministically) by
//     a symlink to some other, otherwise valid, in-root token file —
//     and the open would silently follow it. os.SameFile(lstatInfo,
//     info) is what actually closes that gap: it fails unless the
//     handle this function opens and stats is the very entry Lstat
//     saw, so a swapped-in entry, even one Root is willing to open,
//     is still rejected. Only once SameFile holds does this function
//     read from that handle (one bounded read), so the content check
//     is guaranteed to describe the exact same inode Lstat and Stat
//     both already approved.
//
// Any check failure here (Lstat error, wrong type, open error,
// disallowed permission bits, identity mismatch, read error, or
// content that is not exactly tokenHexLength lowercase-hex
// characters) is treated as "no valid token" and causes the caller to
// recreate it: a single atomic rename in writeAndPublishToken
// replaces whatever entry (regular file or symlink) was there, which
// is how a bad entry is actually cleared, without ever writing
// through it.
func readValidTokenInRoot(root *os.Root) (string, bool) {
	lstatInfo, err := root.Lstat(tokenFileName)
	if err != nil {
		return "", false
	}
	if !lstatInfo.Mode().IsRegular() {
		return "", false
	}

	if swapAfterLstatForTest != nil {
		swapAfterLstatForTest(root)
	}

	f, err := root.OpenFile(tokenFileName, tokenReadFlags, 0)
	if err != nil {
		return "", false
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return "", false
	}
	if !info.Mode().IsRegular() || hasDisallowedPermissionBits(info.Mode()) {
		return "", false
	}
	if !os.SameFile(lstatInfo, info) {
		return "", false
	}

	// Read at most one byte more than a valid token could ever be: a
	// bounded read is enough to both get the full content of a
	// genuinely valid token and to reject an oversized file without
	// reading it into memory in full.
	data, err := io.ReadAll(io.LimitReader(f, tokenHexLength+1))
	if err != nil {
		return "", false
	}
	if !isValidTokenHex(data) {
		return "", false
	}
	return string(data), true
}

// isValidTokenHex reports whether data is exactly tokenHexLength bytes
// of lowercase hex (0-9, a-f).
func isValidTokenHex(data []byte) bool {
	if len(data) != tokenHexLength {
		return false
	}
	for _, b := range data {
		switch {
		case b >= '0' && b <= '9':
		case b >= 'a' && b <= 'f':
		default:
			return false
		}
	}
	return true
}

// recreateToken performs the lock-guarded recovery that makes two
// callers racing from the same stale observation (missing file, or
// corrupt content) converge on one published value instead of
// returning two different ones:
//
//  1. Open ONRISE_HOME through an *os.Root (symlink-safe).
//  2. Open (or create, once, forever) tokenLockFileName and block on
//     lockFile until this call holds the exclusive kernel advisory
//     lock on it. Exactly one caller is ever inside steps 3-4 below
//     for a given directory at a time.
//  3. Re-verify with readValidToken *under the lock*, not against
//     whatever this call observed before it held the lock: if the
//     file is valid now (a caller that held the lock earlier already
//     fixed it), return that value without writing anything.
//  4. Only on a genuine miss does this call generate a candidate and
//     publish it via writeAndPublishToken, whose only write to
//     tokenFileName is a single atomic rename.
//
// The lock is released (and the lock file closed) before returning,
// letting the next waiter, if any, proceed to its own step 3. The
// lock file itself is never removed.
func (s *TokenStore) recreateToken() (string, error) {
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return "", fmt.Errorf("config: open %s: %w", s.dir, err)
	}
	defer func() { _ = root.Close() }()

	lockHandle, err := openOrCreateLockFile(root)
	if err != nil {
		return "", fmt.Errorf("config: open %s: %w", filepath.Join(s.dir, tokenLockFileName), err)
	}
	defer func() { _ = lockHandle.Close() }()

	if err := lockFile(lockHandle); err != nil {
		return "", fmt.Errorf("config: lock %s: %w", filepath.Join(s.dir, tokenLockFileName), err)
	}
	defer func() { _ = unlockFile(lockHandle) }()

	if tok, ok := readValidTokenInRoot(root); ok {
		return tok, nil
	}

	return writeAndPublishToken(root)
}

// lockFileOpenRetries bounds openOrCreateLockFile's retry loop. Each
// retry is driven only by a transient error class (fs.ErrExist from
// the exclusive create, or fs.ErrNotExist from the fallback open)
// that a concurrent caller winning or losing the same race can
// produce; any other error is returned immediately, uncounted toward
// this bound.
const lockFileOpenRetries = 20

// openOrCreateLockFile opens tokenLockFileName within root, creating
// it the first time any caller needs it. It never issues a single
// combined O_CREATE (without O_EXCL) open for this: that call —
// root.OpenFile(tokenLockFileName, O_RDWR|O_CREATE, 0o600), one openat
// syscall — was observed by CI to fail with ENOENT under heavy
// goroutine concurrency on darwin (onrise-factory/runtime#40, Actions
// run 50607166614), even though the identical call never reproduces
// the failure on Linux (this repo's CI "ubuntu-latest" job, and this
// development host). openat(2) with O_CREAT is supposed to be a
// single atomic kernel operation with no open-then-create-exclusive
// race in Go's os.Root implementation (both darwin and linux route
// through the same rootOpenFileNolog, itself one openat syscall), and
// reading that implementation does not turn up a two-step sequence in
// this Go version that would explain the ENOENT CI saw; this fix
// treats it as a real but unexplained transient failure, defended
// against the same way this package's own
// internal/signer/file/keyfile.go already guards an analogous
// create/open race with its claimOrOpen pattern (an exclusive-create
// winner publishes; a loser opens what the winner just created), and
// the same shape Go's own os.Root.MkdirAll uses internally ("Try
// again on EEXIST, because the directory may have been created by
// another process or thread between the rootOpenDir and mkdirat
// calls"). openOrCreateLockFile is that same idiom, applied to the
// lock file, with a bounded retry covering every direction of the
// race this package has seen or can construct: EEXIST on the
// exclusive create (another caller just created it), ENOENT on the
// fallback open (that caller's own create had not yet become visible
// to this fallback open), and — the shape CI's failure actually took
// — ENOENT on the exclusive create itself. The first two are an
// ordinary create/open handoff race; the third has no such story in
// this Go version's source, so it is retried defensively rather than
// explained. None of this changes the lock protocol itself: the
// returned *os.File is locked by the caller via lockFile exactly as
// before.
func openOrCreateLockFile(root *os.Root) (*os.File, error) {
	var lastErr error
	for range lockFileOpenRetries {
		f, err := createLockFileExclusive(root)
		if err == nil {
			return f, nil
		}

		switch {
		case errors.Is(err, fs.ErrExist):
			f, err = openExistingLockFile(root)
			if err == nil {
				return f, nil
			}
			if !errors.Is(err, fs.ErrNotExist) {
				return nil, fmt.Errorf("config: open %s: %w", tokenLockFileName, err)
			}
			lastErr = err
		case errors.Is(err, fs.ErrNotExist):
			lastErr = err
		default:
			return nil, fmt.Errorf("config: create %s: %w", tokenLockFileName, err)
		}
	}
	return nil, fmt.Errorf("config: open %s: gave up after %d attempts: %w", tokenLockFileName, lockFileOpenRetries, lastErr)
}

// createLockFileExclusive is openOrCreateLockFile's exclusive-create
// attempt: the winner of a race against every other first caller gets
// *os.File from this call, everyone else gets fs.ErrExist (handled by
// falling back to openExistingLockFile) or, per this function's own
// doc comment, an occasionally observed fs.ErrNotExist (handled by
// retrying this same call). It is a package-level var, not a plain
// function call, so a white-box test can inject either transient
// error — including the fs.ErrNotExist shape CI actually hit — to
// prove openOrCreateLockFile's retry loop recovers from it without
// needing the real OS-level race to fire on the test host.
var createLockFileExclusive = func(root *os.Root) (*os.File, error) {
	return root.OpenFile(tokenLockFileName, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
}

// openExistingLockFile opens the lock file a concurrent caller is
// expected to have just created (the exclusive-create step observed
// fs.ErrExist). It is a package-level var, not a plain function call,
// so a white-box test can inject exactly one transient fs.ErrNotExist
// — the failure mode CI observed on this call's fallback path — to
// prove openOrCreateLockFile's retry loop recovers from it without
// needing the real OS-level race to fire on the test host.
var openExistingLockFile = func(root *os.Root) (*os.File, error) {
	return root.OpenFile(tokenLockFileName, os.O_RDWR, 0)
}

// writeAndPublishToken generates TokenByteLength random bytes, writes
// their hex encoding to a uniquely named temp file within root (an
// exclusive create, so even two publishes inside the same lock epoch
// can never collide on the temp name), syncs and closes it, then
// root.Renames it onto tokenFileName: one atomic syscall that replaces
// whatever was there (missing or corrupt). Callers must hold the
// tokenLockFileName lock before calling this.
func writeAndPublishToken(root *os.Root) (string, error) {
	buf := make([]byte, TokenByteLength)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("config: generate token: %w", err)
	}
	tok := hex.EncodeToString(buf)

	tmpName := fmt.Sprintf("%s.tmp-%d-%d", tokenFileName, os.Getpid(), time.Now().UnixNano())
	f, err := root.OpenFile(tmpName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("config: create temp token file %s: %w", tmpName, err)
	}

	if werr := writeSyncCloseToken(f, tmpName, tok); werr != nil {
		_ = root.Remove(tmpName)
		return "", werr
	}

	if rerr := root.Rename(tmpName, tokenFileName); rerr != nil {
		_ = root.Remove(tmpName)
		return "", fmt.Errorf("config: rename %s to %s: %w", tmpName, tokenFileName, rerr)
	}

	return tok, nil
}

// writeSyncCloseToken writes tok to f, syncs it, then closes it. It
// does no cleanup of its own; the caller removes the temp file on any
// error this returns.
func writeSyncCloseToken(f *os.File, displayName, tok string) error {
	if _, err := f.Write([]byte(tok)); err != nil {
		_ = f.Close()
		return fmt.Errorf("config: write %s: %w", displayName, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("config: sync %s: %w", displayName, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("config: close %s: %w", displayName, err)
	}
	return nil
}
