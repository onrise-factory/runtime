package config

import (
	"bytes"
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

	lockHandle, err := root.OpenFile(tokenLockFileName, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatalf("open lock file: %v", err)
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
	lockHandle, err := root.OpenFile(tokenLockFileName, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatalf("open lock file: %v", err)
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
		lockHandle, err := root.OpenFile(tokenLockFileName, os.O_RDWR|os.O_CREATE, 0o600)
		if err != nil {
			t.Fatalf("open lock file: %v", err)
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
