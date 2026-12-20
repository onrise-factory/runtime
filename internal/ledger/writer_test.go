package ledger_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/onrise-factory/runtime/internal/ledger"
)

func TestWriter_WriteThenCorrectRecordsSupersedesDigest(t *testing.T) {
	home := t.TempDir()
	w, err := ledger.NewWriter(ledger.WithHome(home))
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	signer := deterministicSigner("writer-key")
	const runID = "run-writer-1"

	in0 := baseValidInput()
	in0.Run.ID = runID
	stmt0, err := ledger.Build(in0)
	if err != nil {
		t.Fatalf("Build seq0: %v", err)
	}
	env0, err := ledger.Sign(context.Background(), signer, stmt0)
	if err != nil {
		t.Fatalf("Sign seq0: %v", err)
	}
	returnedDigest0, err := w.Write(runID, 0, env0)
	if err != nil {
		t.Fatalf("Write seq0: %v", err)
	}

	path0 := filepath.Join(home, "evidence", runID, "0.dsse.json")
	bytes0, err := os.ReadFile(path0) //nolint:gosec // path0 is a path this test built itself under t.TempDir()
	if err != nil {
		t.Fatalf("read seq0 file: %v", err)
	}
	sum0 := sha256.Sum256(bytes0)
	wantDigest := hex.EncodeToString(sum0[:])
	if returnedDigest0 != wantDigest {
		t.Errorf("Write returned digest %q, want sha256(file bytes) %q", returnedDigest0, wantDigest)
	}

	in1 := baseValidInput()
	in1.Run.ID = runID
	in1.Supersedes = &wantDigest
	stmt1, err := ledger.Build(in1)
	if err != nil {
		t.Fatalf("Build seq1: %v", err)
	}
	env1, err := ledger.Sign(context.Background(), signer, stmt1)
	if err != nil {
		t.Fatalf("Sign seq1: %v", err)
	}
	if _, err := w.Write(runID, 1, env1); err != nil {
		t.Fatalf("Write seq1: %v", err)
	}

	path1 := filepath.Join(home, "evidence", runID, "1.dsse.json")
	data1, err := os.ReadFile(path1) //nolint:gosec // path1 is a path this test built itself under t.TempDir()
	if err != nil {
		t.Fatalf("read seq1 file: %v", err)
	}
	var decodedEnv ledger.Envelope
	if err := json.Unmarshal(data1, &decodedEnv); err != nil {
		t.Fatalf("decode seq1 envelope: %v", err)
	}
	payload, err := base64.StdEncoding.DecodeString(decodedEnv.Payload)
	if err != nil {
		t.Fatalf("decode seq1 payload: %v", err)
	}
	var tree map[string]any
	if err := json.Unmarshal(payload, &tree); err != nil {
		t.Fatalf("unmarshal seq1 statement: %v", err)
	}
	got, _ := tree["predicate"].(map[string]any)["supersedes"].(string)
	if got != wantDigest {
		t.Errorf("predicate.supersedes = %q, want %q (sha256 of seq0's file bytes)", got, wantDigest)
	}
}

func TestWriter_SecondWriteToSameSeqFailsAndLeavesFirstFileUnchanged(t *testing.T) {
	home := t.TempDir()
	w, err := ledger.NewWriter(ledger.WithHome(home))
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	signer := deterministicSigner("writer-key-2")
	const runID = "run-writer-2"

	in := baseValidInput()
	in.Run.ID = runID
	stmt, err := ledger.Build(in)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	env, err := ledger.Sign(context.Background(), signer, stmt)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if _, err := w.Write(runID, 0, env); err != nil {
		t.Fatalf("first Write: %v", err)
	}

	path := filepath.Join(home, "evidence", runID, "0.dsse.json")
	before, err := os.ReadFile(path) //nolint:gosec // path is a path this test built itself under t.TempDir()
	if err != nil {
		t.Fatalf("read file after first write: %v", err)
	}

	in2 := baseValidInput()
	in2.Run.ID = runID
	in2.Stage = "review" // a different envelope, to prove it is never written over
	stmt2, err := ledger.Build(in2)
	if err != nil {
		t.Fatalf("Build second: %v", err)
	}
	env2, err := ledger.Sign(context.Background(), signer, stmt2)
	if err != nil {
		t.Fatalf("Sign second: %v", err)
	}

	_, err = w.Write(runID, 0, env2)
	if err == nil {
		t.Fatalf("second Write to seq 0: want error, got nil")
	}
	if !errors.Is(err, fs.ErrExist) {
		t.Errorf("second Write error = %v, want errors.Is(err, fs.ErrExist)", err)
	}

	after, err := os.ReadFile(path) //nolint:gosec // path is a path this test built itself under t.TempDir()
	if err != nil {
		t.Fatalf("read file after second write: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("file bytes changed after a failed second write")
	}
}
