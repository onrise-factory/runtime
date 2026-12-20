package config

import (
	"os"
	"path/filepath"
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
