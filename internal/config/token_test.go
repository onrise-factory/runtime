package config

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestTokenStore_Token_GeneratesAndPersistsOnFirstUse(t *testing.T) {
	dir := t.TempDir()

	store, err := LoadTokenStore(WithHome(dir))
	if err != nil {
		t.Fatalf("LoadTokenStore: %v", err)
	}

	tok, err := store.Token()
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if len(tok) != tokenHexLength || !isValidTokenHex([]byte(tok)) {
		t.Fatalf("Token = %q, want %d lowercase-hex characters", tok, tokenHexLength)
	}

	path := filepath.Join(dir, tokenFileName)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat %s: %v", path, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("token file perm = %o, want %o", perm, 0o600)
	}

	onDisk, err := os.ReadFile(path) //nolint:gosec // test-only: path built from t.TempDir()
	if err != nil {
		t.Fatalf("ReadFile %s: %v", path, err)
	}
	if string(onDisk) != tok {
		t.Errorf("on-disk token %q != Token() return %q", onDisk, tok)
	}

	tok2, err := store.Token()
	if err != nil {
		t.Fatalf("Token (second call, same store): %v", err)
	}
	if tok2 != tok {
		t.Errorf("Token (second call) = %q, want identical %q (persisted, not regenerated)", tok2, tok)
	}

	other, err := LoadTokenStore(WithHome(dir))
	if err != nil {
		t.Fatalf("LoadTokenStore (second store, same dir): %v", err)
	}
	tok3, err := other.Token()
	if err != nil {
		t.Fatalf("Token (second store): %v", err)
	}
	if tok3 != tok {
		t.Errorf("Token (second store, same dir) = %q, want identical %q (persisted across reloads)", tok3, tok)
	}
}

// startBarrier returns a channel that n goroutines should block on
// before doing the work under test, and a function the caller invokes
// once all n are blocked, releasing them together so their calls
// actually overlap instead of running as a serialized loop.
func startBarrier(n int) (wait <-chan struct{}, ready *sync.WaitGroup, release func()) {
	ch := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(n)
	return ch, &wg, func() { close(ch) }
}

func readTokenFileNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir %s: %v", dir, err)
	}
	var names []string
	for _, e := range entries {
		if e.Name() == tokenFileName {
			names = append(names, e.Name())
		}
	}
	return names
}

// assertNoStrayFiles fails the test if dir holds any entry other than
// tokenFileName and tokenLockFileName — in particular, a leftover
// writeAndPublishToken temp file (token.tmp-<pid>-<nanos>) that a
// failed cleanup left behind.
func assertNoStrayFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir %s: %v", dir, err)
	}
	for _, e := range entries {
		if e.Name() != tokenFileName && e.Name() != tokenLockFileName {
			t.Errorf("unexpected entry in %s: %q (want only %q and %q)", dir, e.Name(), tokenFileName, tokenLockFileName)
		}
	}
}

func TestTokenStore_Token_ConcurrentFirstUseRace(t *testing.T) {
	dir := t.TempDir()
	const n = 8

	start, ready, release := startBarrier(n)
	results := make([]string, n)
	errs := make([]error, n)

	for i := 0; i < n; i++ {
		store, err := LoadTokenStore(WithHome(dir))
		if err != nil {
			t.Fatalf("LoadTokenStore[%d]: %v", i, err)
		}
		go func(i int, s *TokenStore) {
			defer ready.Done()
			<-start
			results[i], errs[i] = s.Token()
		}(i, store)
	}
	release()
	ready.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("Token[%d]: %v", i, err)
		}
	}

	names := readTokenFileNames(t, dir)
	if len(names) != 1 {
		t.Fatalf("token files in %s = %v, want exactly one", dir, names)
	}
	assertNoStrayFiles(t, dir)

	onDisk, err := os.ReadFile(filepath.Join(dir, tokenFileName)) //nolint:gosec // test-only: path built from t.TempDir()
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	for i, got := range results {
		if got != string(onDisk) {
			t.Errorf("results[%d] = %q, want identical to on-disk value %q", i, got, onDisk)
		}
	}
}

func TestTokenStore_Token_ConcurrentCorruptContentRace(t *testing.T) {
	dir := t.TempDir()
	const n = 8
	const garbage = "not-a-valid-token"

	if err := os.WriteFile(filepath.Join(dir, tokenFileName), []byte(garbage), 0o600); err != nil {
		t.Fatalf("seed garbage token file: %v", err)
	}

	start, ready, release := startBarrier(n)
	results := make([]string, n)
	errs := make([]error, n)

	for i := 0; i < n; i++ {
		store, err := LoadTokenStore(WithHome(dir))
		if err != nil {
			t.Fatalf("LoadTokenStore[%d]: %v", i, err)
		}
		go func(i int, s *TokenStore) {
			defer ready.Done()
			<-start
			results[i], errs[i] = s.Token()
		}(i, store)
	}
	release()
	ready.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("Token[%d]: %v", i, err)
		}
	}

	names := readTokenFileNames(t, dir)
	if len(names) != 1 {
		t.Fatalf("token files in %s = %v, want exactly one", dir, names)
	}
	assertNoStrayFiles(t, dir)

	onDisk, err := os.ReadFile(filepath.Join(dir, tokenFileName)) //nolint:gosec // test-only: path built from t.TempDir()
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(onDisk) == garbage {
		t.Fatalf("on-disk token still equals seeded garbage %q; recreation did not happen", garbage)
	}
	for i, got := range results {
		if got != string(onDisk) {
			t.Errorf("results[%d] = %q, want identical to on-disk value %q", i, got, onDisk)
		}
		if got == garbage {
			t.Errorf("results[%d] = seeded garbage %q, want a freshly generated token", i, garbage)
		}
	}
}

func TestTokenStore_Token_WaitsForLiveLockHolder(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, tokenFileName), []byte("garbage"), 0o600); err != nil {
		t.Fatalf("seed garbage token file: %v", err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer func() { _ = root.Close() }()

	lockHandle, err := openOrCreateLockFile(root)
	if err != nil {
		t.Fatalf("openOrCreateLockFile: %v", err)
	}
	defer func() { _ = lockHandle.Close() }()
	if err := lockFile(lockHandle); err != nil {
		t.Fatalf("lockFile: %v", err)
	}

	store, err := LoadTokenStore(WithHome(dir))
	if err != nil {
		t.Fatalf("LoadTokenStore: %v", err)
	}

	done := make(chan struct{})
	var got string
	var gotErr error
	go func() {
		got, gotErr = store.Token()
		close(done)
	}()

	select {
	case <-done:
		t.Fatal("Token returned while the lock was still held by this test; it should block")
	case <-time.After(150 * time.Millisecond):
		// expected: still blocked
	}

	known, perr := writeAndPublishToken(root)
	if perr != nil {
		t.Fatalf("writeAndPublishToken: %v", perr)
	}
	if err := unlockFile(lockHandle); err != nil {
		t.Fatalf("unlockFile: %v", err)
	}

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Token did not return after the lock was released")
	}
	if gotErr != nil {
		t.Fatalf("Token: %v", gotErr)
	}
	if got != known {
		t.Errorf("Token = %q, want the value published while it waited: %q", got, known)
	}

	onDisk, err := os.ReadFile(filepath.Join(dir, tokenFileName)) //nolint:gosec // test-only: path built from t.TempDir()
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(onDisk) != known {
		t.Errorf("on-disk token = %q, want %q (waiter must not have published over the holder)", onDisk, known)
	}
}

func TestTokenStore_Token_UnheldLockFileDoesNotDelay(t *testing.T) {
	dir := t.TempDir()

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	lockHandle, err := openOrCreateLockFile(root)
	if err != nil {
		t.Fatalf("openOrCreateLockFile: %v", err)
	}
	if err := lockHandle.Close(); err != nil { // nobody holds the lock after this
		t.Fatalf("close lock file: %v", err)
	}
	if err := root.Close(); err != nil {
		t.Fatalf("close root: %v", err)
	}

	store, err := LoadTokenStore(WithHome(dir))
	if err != nil {
		t.Fatalf("LoadTokenStore: %v", err)
	}

	done := make(chan struct{})
	go func() {
		_, _ = store.Token()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Token was delayed by an unheld, pre-existing lock file")
	}
}

func TestTokenStore_Token_RecreatesAfterFileRemoved(t *testing.T) {
	dir := t.TempDir()
	store, err := LoadTokenStore(WithHome(dir))
	if err != nil {
		t.Fatalf("LoadTokenStore: %v", err)
	}

	t1, err := store.Token()
	if err != nil {
		t.Fatalf("Token (first): %v", err)
	}

	path := filepath.Join(dir, tokenFileName)
	if err := os.Remove(path); err != nil {
		t.Fatalf("Remove %s: %v", path, err)
	}

	t2, err := store.Token()
	if err != nil {
		t.Fatalf("Token (after removal): %v", err)
	}
	if t2 == t1 {
		t.Errorf("Token (after removal) = %q, want a different value than the removed %q", t2, t1)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat %s: %v", path, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("token file perm = %o, want %o", perm, 0o600)
	}
	onDisk, err := os.ReadFile(path) //nolint:gosec // test-only: path built from t.TempDir()
	if err != nil {
		t.Fatalf("ReadFile %s: %v", path, err)
	}
	if string(onDisk) != t2 {
		t.Errorf("on-disk token %q != Token() return %q", onDisk, t2)
	}
}

func TestTokenStore_Token_RecreatesAfterCorruptContent(t *testing.T) {
	sameLengthNonHex := make([]byte, tokenHexLength)
	for i := range sameLengthNonHex {
		sameLengthNonHex[i] = 'z' // not a valid hex digit
	}

	cases := []struct {
		name    string
		garbage string
	}{
		{"too short", "deadbeef"},
		{"right length, non-hex", string(sameLengthNonHex)},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, tokenFileName)
			if err := os.WriteFile(path, []byte(tc.garbage), 0o600); err != nil {
				t.Fatalf("seed garbage: %v", err)
			}

			store, err := LoadTokenStore(WithHome(dir))
			if err != nil {
				t.Fatalf("LoadTokenStore: %v", err)
			}

			tok, err := store.Token()
			if err != nil {
				t.Fatalf("Token: %v", err)
			}
			if !isValidTokenHex([]byte(tok)) {
				t.Fatalf("Token = %q, not valid hex", tok)
			}
			if tok == tc.garbage {
				t.Errorf("Token = %q, want different from the seeded garbage", tok)
			}

			onDisk, err := os.ReadFile(path) //nolint:gosec // test-only: path built from t.TempDir()
			if err != nil {
				t.Fatalf("ReadFile: %v", err)
			}
			if string(onDisk) != tok {
				t.Errorf("on-disk token %q != Token() return %q", onDisk, tok)
			}
		})
	}
}

// assertNoTokenLeak fails the test if any of captured (logger output,
// ...) or err's message contains tokenHex or its uppercase form.
// Mirrors internal/signer/file/logging_test.go's assertNoKeyLeak.
func assertNoTokenLeak(t *testing.T, label, tokenHex string, err error, captured ...[]byte) {
	t.Helper()
	if tokenHex == "" {
		return
	}

	needles := []string{tokenHex, strings.ToUpper(tokenHex)}
	check := func(source string, data []byte) {
		str := string(data)
		for _, n := range needles {
			if strings.Contains(str, n) {
				t.Errorf("%s: %s contains the token", label, source)
			}
		}
	}

	for _, data := range captured {
		check("captured output", data)
	}
	if err != nil {
		check("error message", []byte(err.Error()))
	}
}

func TestTokenStore_NeverLogged(t *testing.T) {
	t.Run("fresh create", func(t *testing.T) {
		dir := t.TempDir()
		var buf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&buf, nil))

		store, err := LoadTokenStore(WithHome(dir), WithLogger(logger))
		if err != nil {
			t.Fatalf("LoadTokenStore: %v", err)
		}
		tok, err := store.Token()
		assertNoTokenLeak(t, "fresh create", tok, err, buf.Bytes())
		if err != nil {
			t.Fatalf("Token: %v", err)
		}
	})

	t.Run("reuse", func(t *testing.T) {
		dir := t.TempDir()
		var buf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&buf, nil))

		store, err := LoadTokenStore(WithHome(dir), WithLogger(logger))
		if err != nil {
			t.Fatalf("LoadTokenStore: %v", err)
		}
		tok, err := store.Token()
		if err != nil {
			t.Fatalf("Token (first): %v", err)
		}
		buf.Reset()

		tok2, err := store.Token()
		assertNoTokenLeak(t, "reuse", tok, err, buf.Bytes())
		assertNoTokenLeak(t, "reuse", tok2, err, buf.Bytes())
		if err != nil {
			t.Fatalf("Token (second): %v", err)
		}
	})

	t.Run("recreate after removal", func(t *testing.T) {
		dir := t.TempDir()
		var buf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&buf, nil))

		store, err := LoadTokenStore(WithHome(dir), WithLogger(logger))
		if err != nil {
			t.Fatalf("LoadTokenStore: %v", err)
		}
		tok, err := store.Token()
		if err != nil {
			t.Fatalf("Token (first): %v", err)
		}
		if err := os.Remove(filepath.Join(dir, tokenFileName)); err != nil {
			t.Fatalf("Remove: %v", err)
		}
		buf.Reset()

		tok2, err := store.Token()
		assertNoTokenLeak(t, "recreate after removal", tok, err, buf.Bytes())
		assertNoTokenLeak(t, "recreate after removal", tok2, err, buf.Bytes())
		if err != nil {
			t.Fatalf("Token (after removal): %v", err)
		}
	})

	t.Run("recreate after corruption", func(t *testing.T) {
		dir := t.TempDir()
		garbage := "not-a-valid-token"
		if err := os.WriteFile(filepath.Join(dir, tokenFileName), []byte(garbage), 0o600); err != nil {
			t.Fatalf("seed garbage: %v", err)
		}
		var buf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&buf, nil))

		store, err := LoadTokenStore(WithHome(dir), WithLogger(logger))
		if err != nil {
			t.Fatalf("LoadTokenStore: %v", err)
		}
		tok, err := store.Token()
		assertNoTokenLeak(t, "recreate after corruption", tok, err, buf.Bytes())
		if err != nil {
			t.Fatalf("Token: %v", err)
		}
	})

	t.Run("concurrent first-use race", func(t *testing.T) {
		dir := t.TempDir()
		const n = 8
		var mu sync.Mutex
		var buf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(syncWriter{&mu, &buf}, nil))

		start, ready, release := startBarrier(n)
		results := make([]string, n)
		for i := 0; i < n; i++ {
			store, err := LoadTokenStore(WithHome(dir), WithLogger(logger))
			if err != nil {
				t.Fatalf("LoadTokenStore[%d]: %v", i, err)
			}
			go func(i int, s *TokenStore) {
				defer ready.Done()
				<-start
				tok, _ := s.Token()
				results[i] = tok
			}(i, store)
		}
		release()
		ready.Wait()

		for i, tok := range results {
			assertNoTokenLeak(t, "concurrent first-use race", tok, nil, buf.Bytes())
			_ = i
		}
	})

	t.Run("live lock holder", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, tokenFileName), []byte("garbage"), 0o600); err != nil {
			t.Fatalf("seed garbage: %v", err)
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatalf("OpenRoot: %v", err)
		}
		defer func() { _ = root.Close() }()
		lockHandle, err := openOrCreateLockFile(root)
		if err != nil {
			t.Fatalf("openOrCreateLockFile: %v", err)
		}
		defer func() { _ = lockHandle.Close() }()
		if err := lockFile(lockHandle); err != nil {
			t.Fatalf("lockFile: %v", err)
		}

		var buf bytes.Buffer
		logger := slog.New(slog.NewTextHandler(&buf, nil))
		store, err := LoadTokenStore(WithHome(dir), WithLogger(logger))
		if err != nil {
			t.Fatalf("LoadTokenStore: %v", err)
		}

		done := make(chan struct{})
		var got string
		go func() {
			got, _ = store.Token()
			close(done)
		}()

		known, perr := writeAndPublishToken(root)
		if perr != nil {
			t.Fatalf("writeAndPublishToken: %v", perr)
		}
		if err := unlockFile(lockHandle); err != nil {
			t.Fatalf("unlockFile: %v", err)
		}
		<-done

		assertNoTokenLeak(t, "live lock holder", known, nil, buf.Bytes())
		assertNoTokenLeak(t, "live lock holder", got, nil, buf.Bytes())
	})
}

// syncWriter serializes concurrent writes to an underlying buffer, so
// several goroutines' loggers (in the "never logged" concurrent
// subtest) can safely share one bytes.Buffer.
type syncWriter struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (w syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}

// TestOpenOrCreateLockFile_RetriesTransientNotExistOnFallbackOpen
// reproduces, deterministically, the shape of the race CI caught on
// darwin (PR #40, run 50607166614): a caller's exclusive create of
// token.lock observes fs.ErrExist (another caller already created
// it), but the fallback open of that just-reported-to-exist file
// transiently reports fs.ErrNotExist. openExistingLockFile is a
// package-level var precisely so this test can inject that one
// transient failure without needing the real OS-level race to fire on
// this host, and assert the retry loop recovers instead of giving up.
func TestOpenOrCreateLockFile_RetriesTransientNotExistOnFallbackOpen(t *testing.T) {
	dir := t.TempDir()
	// Pre-create the lock file so the exclusive-create step always
	// observes ErrExist, forcing every attempt through the
	// fallback-open path this test exercises.
	if err := os.WriteFile(filepath.Join(dir, tokenLockFileName), nil, 0o600); err != nil {
		t.Fatalf("seed lock file: %v", err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer func() { _ = root.Close() }()

	prev := openExistingLockFile
	defer func() { openExistingLockFile = prev }()
	calls := 0
	openExistingLockFile = func(r *os.Root) (*os.File, error) {
		calls++
		if calls == 1 {
			return nil, fmt.Errorf("openat %s: %w", tokenLockFileName, fs.ErrNotExist)
		}
		return prev(r)
	}

	f, err := openOrCreateLockFile(root)
	if err != nil {
		t.Fatalf("openOrCreateLockFile: %v", err)
	}
	defer func() { _ = f.Close() }()

	if calls < 2 {
		t.Errorf("openExistingLockFile called %d times, want at least 2 (one transient failure, then a retry that succeeds)", calls)
	}
}

// TestOpenOrCreateLockFile_RetriesTransientNotExistOnCreateCall exercises
// the failure CI actually observed on darwin (onrise-factory/runtime#40,
// Actions run 50607166614): the exclusive-create open itself — not the
// fallback open TestOpenOrCreateLockFile_RetriesTransientNotExistOnFallbackOpen
// exercises — returning a transient fs.ErrNotExist.
func TestOpenOrCreateLockFile_RetriesTransientNotExistOnCreateCall(t *testing.T) {
	dir := t.TempDir()

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer func() { _ = root.Close() }()

	prev := createLockFileExclusive
	defer func() { createLockFileExclusive = prev }()
	calls := 0
	createLockFileExclusive = func(r *os.Root) (*os.File, error) {
		calls++
		if calls <= 3 {
			return nil, fmt.Errorf("openat %s: %w", tokenLockFileName, fs.ErrNotExist)
		}
		return prev(r)
	}

	f, err := openOrCreateLockFile(root)
	if err != nil {
		t.Fatalf("openOrCreateLockFile: %v", err)
	}
	defer func() { _ = f.Close() }()

	if calls != 4 {
		t.Errorf("createLockFileExclusive called %d times, want exactly 4 (3 transient failures, then a retry that succeeds)", calls)
	}
}

// TestOpenOrCreateLockFile_GivesUpAfterPersistentNotExistOnCreateCall
// asserts the bounded retry loop still gives up, with a wrapped
// fs.ErrNotExist, when the exclusive-create open never stops failing
// with ENOENT — the loop must not spin forever.
func TestOpenOrCreateLockFile_GivesUpAfterPersistentNotExistOnCreateCall(t *testing.T) {
	dir := t.TempDir()

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer func() { _ = root.Close() }()

	prev := createLockFileExclusive
	defer func() { createLockFileExclusive = prev }()
	calls := 0
	createLockFileExclusive = func(_ *os.Root) (*os.File, error) {
		calls++
		return nil, fmt.Errorf("openat %s: %w", tokenLockFileName, fs.ErrNotExist)
	}

	_, err = openOrCreateLockFile(root)
	if err == nil {
		t.Fatal("openOrCreateLockFile: want an error after persistent ENOENT, got nil")
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("openOrCreateLockFile error = %v, want it to wrap fs.ErrNotExist", err)
	}
	if calls != lockFileOpenRetries {
		t.Errorf("createLockFileExclusive called %d times, want exactly %d (the bounded retry count)", calls, lockFileOpenRetries)
	}
}

// TestOpenOrCreateLockFile_ConcurrentFirstCallersAllSucceed exercises
// the lock-file open path under heavy goroutine concurrency, the
// exact code path CI's darwin run observed failing with ENOENT. It
// cannot force that OS-level race on this (Linux) host, but with a
// non-retried single O_CREATE open it would have been just as likely
// to pass here as the original code's own (also Linux-passing)
// TestTokenStore_Token_ConcurrentFirstUseRace was — the point of this
// test is to maximize contention on this one function specifically,
// and to be run with `go test -count=20` to build confidence the
// retry path is not itself flaky.
func TestOpenOrCreateLockFile_ConcurrentFirstCallersAllSucceed(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	defer func() { _ = root.Close() }()

	const n = 64
	start, ready, release := startBarrier(n)
	files := make([]*os.File, n)
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			defer ready.Done()
			<-start
			files[i], errs[i] = openOrCreateLockFile(root)
		}(i)
	}
	release()
	ready.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("openOrCreateLockFile[%d]: %v", i, err)
		}
	}
	for _, f := range files {
		if f != nil {
			_ = f.Close()
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	lockCount := 0
	for _, e := range entries {
		if e.Name() == tokenLockFileName {
			lockCount++
		}
	}
	if lockCount != 1 {
		t.Errorf("%s entries in %s = %d, want exactly 1", tokenLockFileName, dir, lockCount)
	}
}

func TestTokenStore_Token_RejectsNonExactFileMode(t *testing.T) {
	// AC6 requires mode 0600 exactly, not merely "no wider than
	// 0600": a file at 0400, 0200 or 0000 is just as wrong as one at
	// 0644, since writeAndPublishToken always creates the file at
	// exactly 0600 — anything else means some other process touched
	// it, and must be rejected and recreated the same way.
	modes := []os.FileMode{0o644, 0o400, 0o200, 0o000}

	for _, mode := range modes {
		t.Run(mode.String(), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, tokenFileName)
			seeded := make([]byte, tokenHexLength)
			for i := range seeded {
				seeded[i] = 'a'
			}
			if err := os.WriteFile(path, seeded, mode); err != nil { //nolint:gosec // deliberately not 0600: exercises the refusal path
				t.Fatalf("seed token file at mode %s: %v", mode, err)
			}
			// os.WriteFile only sets the mode when it creates the
			// file; force it here since os.WriteFile's umask-applied
			// create can leave a narrower-than-requested mode.
			if err := os.Chmod(path, mode); err != nil { //nolint:gosec // deliberately not 0600: exercises the refusal path
				t.Fatalf("chmod token file to mode %s: %v", mode, err)
			}

			store, err := LoadTokenStore(WithHome(dir))
			if err != nil {
				t.Fatalf("LoadTokenStore: %v", err)
			}

			tok, err := store.Token()
			if err != nil {
				t.Fatalf("Token: %v", err)
			}
			if tok == string(seeded) {
				t.Errorf("Token = %q, want a fresh value (a mode-%s file must never be accepted as valid, AC6)", tok, mode)
			}

			info, err := os.Stat(path)
			if err != nil {
				t.Fatalf("Stat %s: %v", path, err)
			}
			if perm := info.Mode().Perm(); perm != 0o600 {
				t.Errorf("token file perm = %o, want %o", perm, 0o600)
			}

			onDisk, err := os.ReadFile(path) //nolint:gosec // test-only: path built from t.TempDir()
			if err != nil {
				t.Fatalf("ReadFile: %v", err)
			}
			if string(onDisk) != tok {
				t.Errorf("on-disk token %q != Token() return %q", onDisk, tok)
			}
		})
	}
}

func TestTokenStore_Token_RejectsSymlinkToOutsideFile(t *testing.T) {
	dir := t.TempDir()
	outsideDir := t.TempDir()

	outsideValue := make([]byte, tokenHexLength)
	for i := range outsideValue {
		outsideValue[i] = 'b'
	}
	outsidePath := filepath.Join(outsideDir, "outside-token")
	if err := os.WriteFile(outsidePath, outsideValue, 0o600); err != nil {
		t.Fatalf("seed outside file: %v", err)
	}

	tokenPath := filepath.Join(dir, tokenFileName)
	if err := os.Symlink(outsidePath, tokenPath); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	store, err := LoadTokenStore(WithHome(dir))
	if err != nil {
		t.Fatalf("LoadTokenStore: %v", err)
	}

	tok, err := store.Token()
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if tok == string(outsideValue) {
		t.Errorf("Token = %q, want a fresh value (a symlink to an outside file must never be accepted as valid)", tok)
	}

	info, err := os.Lstat(tokenPath)
	if err != nil {
		t.Fatalf("Lstat %s: %v", tokenPath, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		t.Errorf("%s is still a symlink; want it replaced by a regular file", tokenPath)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("%s perm = %o, want %o", tokenPath, perm, 0o600)
	}

	onDisk, err := os.ReadFile(tokenPath) //nolint:gosec // test-only: path built from t.TempDir()
	if err != nil {
		t.Fatalf("ReadFile %s: %v", tokenPath, err)
	}
	if string(onDisk) != tok {
		t.Errorf("on-disk token %q != Token() return %q", onDisk, tok)
	}

	outsideOnDisk, err := os.ReadFile(outsidePath) //nolint:gosec // test-only: path built from t.TempDir()
	if err != nil {
		t.Fatalf("ReadFile %s: %v", outsidePath, err)
	}
	if string(outsideOnDisk) != string(outsideValue) {
		t.Errorf("outside file %s was modified: got %q, want unchanged %q", outsidePath, outsideOnDisk, outsideValue)
	}
}

// TestTokenStore_Token_RejectsSymlinkToInsideFile is the inside-root
// counterpart of TestTokenStore_Token_RejectsSymlinkToOutsideFile: a
// "token" that is a symlink to a different, otherwise perfectly valid
// 0600 token file in the SAME ONRISE_HOME directory must still be
// rejected. *os.Root's own OpenFile would otherwise silently follow
// such a symlink (Root only refuses a symlink that escapes the root;
// one that stays inside is ordinary path traversal to Root), so
// detecting this case depends on readValidTokenInRoot's Lstat (which
// never follows) running before any open is attempted — not on the
// open call itself.
func TestTokenStore_Token_RejectsSymlinkToInsideFile(t *testing.T) {
	dir := t.TempDir()

	insideValue := make([]byte, tokenHexLength)
	for i := range insideValue {
		insideValue[i] = 'c'
	}
	insidePath := filepath.Join(dir, "inside-token")
	if err := os.WriteFile(insidePath, insideValue, 0o600); err != nil {
		t.Fatalf("seed inside file: %v", err)
	}

	tokenPath := filepath.Join(dir, tokenFileName)
	if err := os.Symlink(insidePath, tokenPath); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	store, err := LoadTokenStore(WithHome(dir))
	if err != nil {
		t.Fatalf("LoadTokenStore: %v", err)
	}

	tok, err := store.Token()
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if tok == string(insideValue) {
		t.Errorf("Token = %q, want a fresh value (a symlink to another, even valid, in-root file must never be accepted as valid)", tok)
	}

	info, err := os.Lstat(tokenPath)
	if err != nil {
		t.Fatalf("Lstat %s: %v", tokenPath, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		t.Errorf("%s is still a symlink; want it replaced by a regular file", tokenPath)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("%s perm = %o, want %o", tokenPath, perm, 0o600)
	}

	onDisk, err := os.ReadFile(tokenPath) //nolint:gosec // test-only: path built from t.TempDir()
	if err != nil {
		t.Fatalf("ReadFile %s: %v", tokenPath, err)
	}
	if string(onDisk) != tok {
		t.Errorf("on-disk token %q != Token() return %q", onDisk, tok)
	}

	insideOnDisk, err := os.ReadFile(insidePath) //nolint:gosec // test-only: path built from t.TempDir()
	if err != nil {
		t.Fatalf("ReadFile %s: %v", insidePath, err)
	}
	if string(insideOnDisk) != string(insideValue) {
		t.Errorf("inside target file %s was modified: got %q, want unchanged %q", insidePath, insideOnDisk, insideValue)
	}
}

// TestTokenStore_Token_RejectsEntrySwappedInAfterLstat proves
// readValidTokenInRoot does not simply trust that the regular file
// its Lstat observed is still what its later Stat/read see: using the
// swapAfterLstatForTest seam, it replaces "token" (a plain regular
// file, so Lstat's own type check passes) with a symlink to a
// different, otherwise perfectly valid, in-root token file in the
// exact window between readValidTokenInRoot's Lstat and its
// OpenFile — the same window a real concurrent writer could win,
// which this seam exists to make deterministic for a test. *os.Root's
// OpenFile follows that symlink (it resolves inside the root), so
// without the os.SameFile check this would return the swapped-in
// file's value; with it, the mismatched identity is caught and the
// caller recreates the token instead.
func TestTokenStore_Token_RejectsEntrySwappedInAfterLstat(t *testing.T) {
	dir := t.TempDir()

	original := make([]byte, tokenHexLength)
	for i := range original {
		original[i] = 'd'
	}
	tokenPath := filepath.Join(dir, tokenFileName)
	if err := os.WriteFile(tokenPath, original, 0o600); err != nil {
		t.Fatalf("seed original token file: %v", err)
	}

	insideValue := make([]byte, tokenHexLength)
	for i := range insideValue {
		insideValue[i] = 'e'
	}
	insidePath := filepath.Join(dir, "inside-token")
	if err := os.WriteFile(insidePath, insideValue, 0o600); err != nil {
		t.Fatalf("seed inside file: %v", err)
	}

	prev := swapAfterLstatForTest
	defer func() { swapAfterLstatForTest = prev }()
	swapAfterLstatForTest = func(root *os.Root) {
		swapAfterLstatForTest = nil // fire exactly once
		if err := os.Remove(tokenPath); err != nil {
			t.Fatalf("remove %s: %v", tokenPath, err)
		}
		// The symlink target must be relative: *os.Root refuses an
		// absolute symlink target outright (regardless of where it
		// points), so an absolute target here would be rejected for
		// that reason alone and would not exercise the follow-an-
		// in-root-symlink path this test targets.
		if err := os.Symlink("inside-token", tokenPath); err != nil {
			t.Fatalf("symlink %s -> inside-token: %v", tokenPath, err)
		}
	}

	store, err := LoadTokenStore(WithHome(dir))
	if err != nil {
		t.Fatalf("LoadTokenStore: %v", err)
	}

	tok, err := store.Token()
	if err != nil {
		t.Fatalf("Token: %v", err)
	}
	if tok == string(insideValue) {
		t.Errorf("Token = %q, want a fresh value (an entry swapped in after Lstat must never be accepted, even if it resolves to another valid token file)", tok)
	}
	if tok == string(original) {
		t.Errorf("Token = %q, want a fresh value (the original entry Lstat saw is gone; it must not be returned either)", tok)
	}

	info, err := os.Lstat(tokenPath)
	if err != nil {
		t.Fatalf("Lstat %s: %v", tokenPath, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		t.Errorf("%s is still a symlink; want it replaced by a regular file", tokenPath)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("%s perm = %o, want %o", tokenPath, perm, 0o600)
	}

	onDisk, err := os.ReadFile(tokenPath) //nolint:gosec // test-only: path built from t.TempDir()
	if err != nil {
		t.Fatalf("ReadFile %s: %v", tokenPath, err)
	}
	if string(onDisk) != tok {
		t.Errorf("on-disk token %q != Token() return %q", onDisk, tok)
	}

	insideOnDisk, err := os.ReadFile(insidePath) //nolint:gosec // test-only: path built from t.TempDir()
	if err != nil {
		t.Fatalf("ReadFile %s: %v", insidePath, err)
	}
	if string(insideOnDisk) != string(insideValue) {
		t.Errorf("inside target file %s was modified: got %q, want unchanged %q", insidePath, insideOnDisk, insideValue)
	}
}
