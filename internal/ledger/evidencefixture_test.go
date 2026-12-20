package ledger_test

import (
	"context"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/ledger"
	"github.com/onrise-factory/runtime/internal/signer/file"
)

// evidenceFixtureOutDirEnv names the environment variable the "evidence
// record verifies with the independent dsse tool" CI step sets to the
// directory this test should write envelope.json and public-key.hex
// into. The test is a no-op (skipped) when it is unset, so an ordinary
// `go test ./...` run never writes anything.
const evidenceFixtureOutDirEnv = "ONRISE_EVIDENCE_FIXTURE_OUT_DIR"

// TestWriteRealEvidenceFixtureForCI builds a Statement with Build,
// signs it with Sign through a real internal/signer/file.Signer (the
// same signer "onrise key public" and a real Publish call would use),
// and writes it through Writer.Write — the exact code path and exact
// bytes Publish commits to evidence/<run>/<seq>.dsse.json — then copies
// those bytes and the matching public key to the directory the CI step
// names, so the record the independent dsse-demo --verify tool (P0-09)
// checks is one this task's own production code actually produced, not
// a hand-built look-alike.
func TestWriteRealEvidenceFixtureForCI(t *testing.T) {
	outDir := os.Getenv(evidenceFixtureOutDirEnv)
	if outDir == "" {
		t.Skipf("set %s to run this fixture generator", evidenceFixtureOutDirEnv)
	}

	signerHome := t.TempDir()
	signer, err := file.New(file.WithHome(signerHome))
	if err != nil {
		t.Fatalf("file.New: %v", err)
	}

	const runID = "ci-fixture-run"
	in := ledger.Input{
		Run:     ledger.RunInput{ID: runID, StartedAt: time.Unix(0, 0).UTC(), EndedAt: time.Unix(300, 0).UTC()},
		Factory: ledger.FactoryInput{Name: "factory", CSFSVersion: "0.1"},
		Agent:   ledger.AgentInput{Name: "implement", Role: "implement", Model: "model-x"},
		Stage:   "implement",
		Approvals: []ledger.ApprovalInput{{
			Name: "diff-review",
			Kind: "diff",
			Approvers: []ledger.ApproverInput{
				{ID: "1", Decision: "approved", DecidedAt: time.Unix(100, 0).UTC()},
			},
		}},
		Checks: []ledger.CheckInput{{
			Name:    "test",
			Command: "go test ./...",
			Attempts: []ledger.CheckAttemptInput{
				{Number: 1, ExitCode: 0, DurationSeconds: 1, Passed: true},
			},
		}},
		Cost: ledger.CostInput{InputTokens: 10, OutputTokens: 5, Retries: 0},
		ChangeRefs: ledger.ChangeRefsInput{
			Commit: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			Owner:  "onrise-factory",
			Name:   "runtime",
		},
	}
	stmt, err := ledger.Build(in)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	env, err := ledger.Sign(context.Background(), signer, stmt)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	writerHome := t.TempDir()
	w, err := ledger.NewWriter(ledger.WithHome(writerHome))
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}
	if _, err := w.Write(runID, 0, env); err != nil {
		t.Fatalf("Write: %v", err)
	}
	writtenBytes, err := os.ReadFile(filepath.Join(writerHome, "evidence", runID, "0.dsse.json")) //nolint:gosec // writerHome is this test's own t.TempDir()
	if err != nil {
		t.Fatalf("read written evidence file: %v", err)
	}

	if err := os.MkdirAll(outDir, 0o700); err != nil { //nolint:gosec // outDir is a CI-controlled output directory from a fixed env var this test reads for exactly this purpose, not attacker-controlled input
		t.Fatalf("mkdir %s: %v", outDir, err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "envelope.json"), writtenBytes, 0o600); err != nil { //nolint:gosec // see above
		t.Fatalf("write envelope.json: %v", err)
	}

	_, pub, err := signer.KeyID(context.Background())
	if err != nil {
		t.Fatalf("KeyID: %v", err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "public-key.hex"), []byte(hex.EncodeToString(pub)+"\n"), 0o600); err != nil { //nolint:gosec // see above
		t.Fatalf("write public-key.hex: %v", err)
	}
}
