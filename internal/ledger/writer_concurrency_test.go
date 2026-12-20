package ledger_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/onrise-factory/runtime/internal/ledger"
)

// envelopeWithStage builds a signed envelope like signedEnvelope, but
// with a distinct Stage so two envelopes for the same runID are
// guaranteed to encode to different bytes.
func envelopeWithStage(t *testing.T, runID, stage string) ledger.Envelope {
	t.Helper()
	in := baseValidInput()
	in.Run.ID = runID
	in.Stage = stage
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

// TestWriter_ConcurrentWritesNeverCorruptTheWinnersRecord simulates the
// exact interleaving a shared, predictable temp name made possible: one
// Writer (the "loser") opens its temp file first and then pauses before
// writing to it (via a statHook, which fires right after open); a
// second Writer (the "winner"), with no hooks at all, runs to
// completion in the meantime — write, sync, close, link, remove-temp.
// Only once the winner is fully done does the loser resume, write its
// own bytes, sync, close and attempt its own link.
//
// Under the old implementation, both Writers opened the identical fixed
// name ".0.dsse.json.tmp" with O_TRUNC: the loser's early open and the
// winner's later open of that same path share one inode, so the loser's
// write-after-resume silently overwrites the bytes the winner had
// already linked into the final, supposedly-complete record. Under a
// fix that gives every call its own uniquely named, O_EXCL-created temp
// file, the loser's write can never reach any file the winner's link
// made reachable under the final name, so the final record always
// stays exactly the winner's own bytes, and the loser simply gets
// ErrExists.
func TestWriter_ConcurrentWritesNeverCorruptTheWinnersRecord(t *testing.T) {
	home := t.TempDir()
	const runID = "run-concurrent"
	envWinner := envelopeWithStage(t, runID, "implement")
	envLoser := envelopeWithStage(t, runID, "review")
	dataWinner, err := json.Marshal(envWinner)
	if err != nil {
		t.Fatalf("marshal envWinner: %v", err)
	}
	dataLoser, err := json.Marshal(envLoser)
	if err != nil {
		t.Fatalf("marshal envLoser: %v", err)
	}
	if bytes.Equal(dataWinner, dataLoser) {
		t.Fatal("test setup: envWinner and envLoser encode identically")
	}

	loserOpened := make(chan struct{})
	resumeLoser := make(chan struct{})
	first := true
	wLoser, err := ledger.NewWriter(
		ledger.WithHome(home),
		ledger.WithStatHookForTest(func() error {
			if first {
				first = false
				close(loserOpened)
				<-resumeLoser
			}
			return nil
		}),
	)
	if err != nil {
		t.Fatalf("NewWriter (loser): %v", err)
	}
	wWinner, err := ledger.NewWriter(ledger.WithHome(home))
	if err != nil {
		t.Fatalf("NewWriter (winner): %v", err)
	}

	type writeResult struct {
		digest string
		err    error
	}
	loserDone := make(chan writeResult, 1)
	go func() {
		digest, err := wLoser.Write(runID, 0, envLoser)
		loserDone <- writeResult{digest, err}
	}()

	<-loserOpened
	winnerDigest, winnerErr := wWinner.Write(runID, 0, envWinner)
	if winnerErr != nil {
		close(resumeLoser)
		t.Fatalf("winner Write: %v", winnerErr)
	}
	close(resumeLoser)

	loserResult := <-loserDone

	if loserResult.err == nil {
		t.Errorf("loser Write: want an error (ErrExists), got success with digest %q", loserResult.digest)
	} else if !errors.Is(loserResult.err, ledger.ErrExists) {
		t.Errorf("loser Write: err = %v, want errors.Is(err, ErrExists)", loserResult.err)
	}

	dir := filepath.Join(home, "evidence", runID)
	final, err := os.ReadFile(filepath.Join(dir, "0.dsse.json")) //nolint:gosec // dir is this test's own t.TempDir()
	if err != nil {
		t.Fatalf("read final file: %v", err)
	}
	if !bytes.Equal(final, dataWinner) {
		t.Errorf("final record bytes were altered by the loser's concurrent write: got %d bytes, want exactly the winner's %d bytes (digest %s)", len(final), len(dataWinner), winnerDigest)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read run dir: %v", err)
	}
	for _, e := range entries {
		if e.Name() != "0.dsse.json" {
			t.Errorf("stray file left in run dir: %q", e.Name())
		}
	}
}

// TestWriter_PlantedOldStyleTempPathDoesNotAffectSiblingRecord plants,
// at the fixed, predictable per-seq temp path the old implementation
// used, a symlink or a hard link to a sibling's already-complete
// record, then writes a new seq. A fix that never opens that fixed name
// (each call gets its own uniquely named, O_EXCL-created temp file)
// leaves the sibling's bytes untouched no matter what was planted there.
func TestWriter_PlantedOldStyleTempPathDoesNotAffectSiblingRecord(t *testing.T) {
	cases := []struct {
		name string
		link func(t *testing.T, target, linkPath string)
	}{
		{"symlink", func(t *testing.T, target, linkPath string) {
			t.Helper()
			if err := os.Symlink(target, linkPath); err != nil {
				t.Fatalf("create symlink: %v", err)
			}
		}},
		{"hardlink", func(t *testing.T, target, linkPath string) {
			t.Helper()
			if err := os.Link(target, linkPath); err != nil {
				t.Fatalf("create hard link: %v", err)
			}
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			w, err := ledger.NewWriter(ledger.WithHome(home))
			if err != nil {
				t.Fatalf("NewWriter: %v", err)
			}
			const runID = "run-planted-temp"
			env0 := envelopeWithStage(t, runID, "implement")
			if _, err := w.Write(runID, 0, env0); err != nil {
				t.Fatalf("Write seq 0: %v", err)
			}

			dir := filepath.Join(home, "evidence", runID)
			path0 := filepath.Join(dir, "0.dsse.json")
			before, err := os.ReadFile(path0) //nolint:gosec // path0 is this test's own t.TempDir()
			if err != nil {
				t.Fatalf("read seq 0 before: %v", err)
			}

			tc.link(t, path0, filepath.Join(dir, ".1.dsse.json.tmp"))

			env1 := envelopeWithStage(t, runID, "review")
			if _, err := w.Write(runID, 1, env1); err != nil {
				t.Fatalf("Write seq 1: %v", err)
			}

			after, err := os.ReadFile(path0) //nolint:gosec // path0 is this test's own t.TempDir()
			if err != nil {
				t.Fatalf("read seq 0 after: %v", err)
			}
			if !bytes.Equal(before, after) {
				t.Errorf("seq 0's bytes changed after writing seq 1 through a planted old-style temp path (%s)", tc.name)
			}
		})
	}
}
