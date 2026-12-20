package ledger_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/onrise-factory/runtime/internal/ledger"
)

func signedEnvelope(t *testing.T, runID string) ledger.Envelope {
	t.Helper()
	in := baseValidInput()
	in.Run.ID = runID
	stmt, err := ledger.Build(in)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	env, err := ledger.Sign(context.Background(), deterministicSigner("safety-key"), stmt)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	return env
}

func TestWriter_RejectsUnsafeRunID(t *testing.T) {
	cases := []string{"", ".", "..", "../escaped", "a/b", "a\\b"}

	for _, runID := range cases {
		t.Run(runID, func(t *testing.T) {
			parent := t.TempDir()
			home := filepath.Join(parent, "home")
			w, err := ledger.NewWriter(ledger.WithHome(home))
			if err != nil {
				t.Fatalf("NewWriter: %v", err)
			}
			env := signedEnvelope(t, "placeholder")

			_, err = w.Write(runID, 0, env)
			if err == nil {
				t.Fatalf("Write(%q, ...): want error, got nil", runID)
			}

			// Nothing escaped the home directory the Writer was given.
			entries, readErr := os.ReadDir(parent)
			if readErr != nil {
				t.Fatalf("read parent dir: %v", readErr)
			}
			for _, e := range entries {
				if e.Name() != "home" {
					t.Errorf("unexpected entry %q escaped into the parent of ONRISE_HOME", e.Name())
				}
			}
		})
	}
}

func TestWriter_RejectsSymlinkedRunDirectory(t *testing.T) {
	home := t.TempDir()
	outside := t.TempDir()

	evidenceDir := filepath.Join(home, "evidence")
	if err := os.MkdirAll(evidenceDir, 0o700); err != nil {
		t.Fatalf("create evidence dir: %v", err)
	}
	const runID = "run-symlinked"
	if err := os.Symlink(outside, filepath.Join(evidenceDir, runID)); err != nil {
		t.Fatalf("create symlink: %v", err)
	}

	w, err := ledger.NewWriter(ledger.WithHome(home))
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	env := signedEnvelope(t, runID)

	if _, err := w.Write(runID, 0, env); err == nil {
		t.Fatalf("Write through a symlinked run directory: want error, got nil")
	}

	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatalf("read symlink target: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("symlink target directory %s has %d entries, want 0 (nothing written through the symlink)", outside, len(entries))
	}
}

func TestWriter_RejectsSymlinkedEvidenceDirectory(t *testing.T) {
	home := t.TempDir()
	outside := t.TempDir()

	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatalf("create home: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(home, "evidence")); err != nil {
		t.Fatalf("create symlink: %v", err)
	}

	w, err := ledger.NewWriter(ledger.WithHome(home))
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	const runID = "run-1"
	env := signedEnvelope(t, runID)

	if _, err := w.Write(runID, 0, env); err == nil {
		t.Fatalf("Write through a symlinked evidence directory: want error, got nil")
	}

	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatalf("read symlink target: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("symlink target directory %s has %d entries, want 0 (nothing written through the symlink)", outside, len(entries))
	}
}

func TestWriter_FailedWriteLeavesNoPartialFileAndAllowsRetry(t *testing.T) {
	home := t.TempDir()
	injected := errors.New("boom: simulated write failure")
	w, err := ledger.NewWriter(ledger.WithHome(home), ledger.WithWriteHookForTest(func() error { return injected }))
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	const runID = "run-write-fail"
	env := signedEnvelope(t, runID)

	if _, err := w.Write(runID, 0, env); !errors.Is(err, injected) {
		t.Fatalf("Write: err = %v, want errors.Is(err, injected)", err)
	}

	path := filepath.Join(home, "evidence", runID, "0.dsse.json")
	if _, statErr := os.Lstat(path); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("Lstat(%s) = %v, want fs.ErrNotExist: a failed write left a partial file behind", path, statErr)
	}

	retryWriter, err := ledger.NewWriter(ledger.WithHome(home))
	if err != nil {
		t.Fatalf("NewWriter for retry: %v", err)
	}
	if _, err := retryWriter.Write(runID, 0, env); err != nil {
		t.Fatalf("retry Write for the same seq after cleanup: %v", err)
	}
}

func TestWriter_SurfacesCloseErrorAndLeavesNoPartialFile(t *testing.T) {
	home := t.TempDir()
	injected := errors.New("boom: simulated close failure")
	w, err := ledger.NewWriter(ledger.WithHome(home), ledger.WithCloseHookForTest(func() error { return injected }))
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	const runID = "run-close-fail"
	env := signedEnvelope(t, runID)

	if _, err := w.Write(runID, 0, env); !errors.Is(err, injected) {
		t.Fatalf("Write: err = %v, want errors.Is(err, injected)", err)
	}

	path := filepath.Join(home, "evidence", runID, "0.dsse.json")
	if _, statErr := os.Lstat(path); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("Lstat(%s) = %v, want fs.ErrNotExist: a failed close left a partial file behind", path, statErr)
	}
}

func TestWriter_StatFailureRemovesFileByPathAndAllowsRetry(t *testing.T) {
	home := t.TempDir()
	injected := errors.New("boom: simulated stat failure")
	w, err := ledger.NewWriter(ledger.WithHome(home), ledger.WithStatHookForTest(func() error { return injected }))
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	const runID = "run-stat-fail"
	env := signedEnvelope(t, runID)

	if _, err := w.Write(runID, 0, env); !errors.Is(err, injected) {
		t.Fatalf("Write: err = %v, want errors.Is(err, injected)", err)
	}

	// A Stat failure means Write never obtained the file's identity, so
	// cleanup for this path has to remove the entry by name rather than
	// by identity; confirm it still removes it.
	path := filepath.Join(home, "evidence", runID, "0.dsse.json")
	if _, statErr := os.Lstat(path); !errors.Is(statErr, fs.ErrNotExist) {
		t.Errorf("Lstat(%s) = %v, want fs.ErrNotExist: a failed stat left a partial file behind", path, statErr)
	}

	retryWriter, err := ledger.NewWriter(ledger.WithHome(home))
	if err != nil {
		t.Fatalf("NewWriter for retry: %v", err)
	}
	if _, err := retryWriter.Write(runID, 0, env); err != nil {
		t.Fatalf("retry Write for the same seq after cleanup: %v", err)
	}
}

// TestWriter_PartialLeftoverIsCompletedOnRetry simulates what a kill
// between Write's old create-in-place and its fsync+close left behind:
// a file at the final path holding only a byte-for-byte prefix of the
// complete, intended envelope encoding. A rerun with the same envelope
// must converge to exactly one complete, correct file rather than
// treating the truncated leftover as a permanent conflict.
func TestWriter_PartialLeftoverIsCompletedOnRetry(t *testing.T) {
	home := t.TempDir()
	w, err := ledger.NewWriter(ledger.WithHome(home))
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	const runID = "run-partial-leftover"
	env := signedEnvelope(t, runID)

	data, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}

	dir := filepath.Join(home, "evidence", runID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir evidence run dir: %v", err)
	}
	path := filepath.Join(dir, "0.dsse.json")
	truncated := data[:len(data)/2]
	if err := os.WriteFile(path, truncated, 0o600); err != nil {
		t.Fatalf("write simulated partial leftover: %v", err)
	}

	digest, err := w.Write(runID, 0, env)
	if err != nil {
		t.Fatalf("Write after partial leftover: %v", err)
	}

	final, err := os.ReadFile(path) //nolint:gosec // path is this test's own t.TempDir()-rooted fixture path
	if err != nil {
		t.Fatalf("read final file: %v", err)
	}
	if !bytes.Equal(final, data) {
		t.Errorf("final file bytes differ from the complete envelope encoding: got %d bytes, want %d", len(final), len(data))
	}
	sum := sha256.Sum256(final)
	if wantDigest := hex.EncodeToString(sum[:]); digest != wantDigest {
		t.Errorf("Write returned digest %q, want sha256(final file) %q", digest, wantDigest)
	}

	// A further call is now the ordinary idempotent case: the file is
	// complete and matches, so it must report ErrExists, never rewrite
	// or re-link again.
	if _, err := w.Write(runID, 0, env); !errors.Is(err, ledger.ErrExists) {
		t.Errorf("second Write after convergence: err = %v, want errors.Is(err, ErrExists)", err)
	}
}

func TestWriter_ReportsCleanupFailureJoinedWithOriginalError(t *testing.T) {
	home := t.TempDir()
	writeErr := errors.New("boom: simulated write failure")
	removeErr := errors.New("boom: simulated removal failure")
	w, err := ledger.NewWriter(
		ledger.WithHome(home),
		ledger.WithWriteHookForTest(func() error { return writeErr }),
		ledger.WithRemoveHookForTest(func() error { return removeErr }),
	)
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	const runID = "run-cleanup-fail"
	env := signedEnvelope(t, runID)

	_, err = w.Write(runID, 0, env)
	if err == nil {
		t.Fatalf("Write: want error, got nil")
	}
	if !errors.Is(err, writeErr) {
		t.Errorf("Write: err = %v, want errors.Is(err, writeErr)", err)
	}
	if !errors.Is(err, removeErr) {
		t.Errorf("Write: err = %v, want errors.Is(err, removeErr): a cleanup failure must never be silently swallowed", err)
	}
}

// TestWriter_ReportsCleanupFailureAfterLinkFailure simulates, via
// closeHook, another writer completing the same record (final name) in
// the gap between this call finishing its own temp file and attempting
// its own link — so this call's own Link fails with ErrExist — and,
// via removeHook, that call's own cleanup of its now-useless temp file
// also failing. The returned error must report both: the link having
// already existed, and the cleanup failure, never swallowing the
// latter the way a bare "_ = runRoot.Remove(tmpName)" would.
func TestWriter_ReportsCleanupFailureAfterLinkFailure(t *testing.T) {
	home := t.TempDir()
	const runID = "run-link-failure-cleanup"
	env := signedEnvelope(t, runID)

	removeErr := errors.New("boom: simulated removal failure")
	w, err := ledger.NewWriter(
		ledger.WithHome(home),
		ledger.WithCloseHookForTest(func() error {
			path := filepath.Join(home, "evidence", runID, "0.dsse.json")
			if err := os.WriteFile(path, []byte(`{"payloadType":"other"}`), 0o600); err != nil { //nolint:gosec // path is this test's own t.TempDir()
				t.Fatalf("plant a competing complete record: %v", err)
			}
			return nil
		}),
		ledger.WithRemoveHookForTest(func() error { return removeErr }),
	)
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}

	_, err = w.Write(runID, 0, env)
	if err == nil {
		t.Fatal("Write: want error, got nil")
	}
	if !errors.Is(err, ledger.ErrExists) {
		t.Errorf("Write: err = %v, want errors.Is(err, ErrExists)", err)
	}
	if !errors.Is(err, removeErr) {
		t.Errorf("Write: err = %v, want errors.Is(err, removeErr): a cleanup failure after a link failure must never be silently swallowed", err)
	}
}
