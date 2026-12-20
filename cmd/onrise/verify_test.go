package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/ledger"
	"github.com/onrise-factory/runtime/internal/signer/file"
)

// writeVerifyFixture builds a real signed envelope through the same
// internal/signer/file.Signer the CLI's own "key public" subcommand
// uses, writes it and the matching public-key hex file to disk, and
// returns their paths.
func writeVerifyFixture(t *testing.T) (envelopePath, keyPath string) {
	t.Helper()

	home := t.TempDir()
	signer, err := file.New(file.WithHome(home))
	if err != nil {
		t.Fatalf("file.New: %v", err)
	}

	in := ledger.Input{
		Run:     ledger.RunInput{ID: "run-1", StartedAt: time.Unix(0, 0).UTC(), EndedAt: time.Unix(300, 0).UTC()},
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
			Owner:  "acme",
			Name:   "widget",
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
	data, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}

	dir := t.TempDir()
	envelopePath = filepath.Join(dir, "envelope.json")
	if err := os.WriteFile(envelopePath, data, 0o600); err != nil {
		t.Fatalf("write envelope: %v", err)
	}

	_, pub, err := signer.KeyID(context.Background())
	if err != nil {
		t.Fatalf("KeyID: %v", err)
	}
	keyPath = filepath.Join(dir, "public-key.hex")
	if err := os.WriteFile(keyPath, []byte(hex.EncodeToString(pub)+"\n"), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return envelopePath, keyPath
}

func TestRunVerify_ExitCodesAndStdout(t *testing.T) {
	envelopePath, keyPath := writeVerifyFixture(t)

	t.Run("valid file and key", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runVerify(&stdout, &stderr, []string{envelopePath, "--key", keyPath})
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr.String())
		}
		if !strings.Contains(stdout.String(), "valid") {
			t.Errorf("stdout = %q, want it to contain %q", stdout.String(), "valid")
		}
	})

	t.Run("tampered envelope", func(t *testing.T) {
		data, err := os.ReadFile(envelopePath) //nolint:gosec // envelopePath is this test's own writeVerifyFixture output under t.TempDir()
		if err != nil {
			t.Fatalf("read envelope: %v", err)
		}
		var env ledger.Envelope
		if err := json.Unmarshal(data, &env); err != nil {
			t.Fatalf("unmarshal envelope: %v", err)
		}
		env.Signatures[0].Sig = "AAAA" + env.Signatures[0].Sig[4:]
		tampered, err := json.Marshal(env)
		if err != nil {
			t.Fatalf("marshal tampered envelope: %v", err)
		}
		tamperedPath := filepath.Join(t.TempDir(), "tampered.json")
		if err := os.WriteFile(tamperedPath, tampered, 0o600); err != nil {
			t.Fatalf("write tampered envelope: %v", err)
		}

		var stdout, stderr bytes.Buffer
		code := runVerify(&stdout, &stderr, []string{tamperedPath, "--key", keyPath})
		if code != 1 {
			t.Fatalf("exit code = %d, want 1 (stderr=%q)", code, stderr.String())
		}
		if !strings.Contains(stdout.String(), "invalid: bad signature") {
			t.Errorf("stdout = %q, want it to contain %q", stdout.String(), "invalid: bad signature")
		}
	})

	t.Run("key file is not valid hex", func(t *testing.T) {
		badKeyPath := filepath.Join(t.TempDir(), "bad-key.hex")
		if err := os.WriteFile(badKeyPath, []byte("not hex\n"), 0o600); err != nil {
			t.Fatalf("write bad key: %v", err)
		}

		var stdout, stderr bytes.Buffer
		code := runVerify(&stdout, &stderr, []string{envelopePath, "--key", badKeyPath})
		if code != 2 {
			t.Fatalf("exit code = %d, want 2 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
		}
	})

	t.Run("missing file argument", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		code := runVerify(&stdout, &stderr, []string{"--key", keyPath})
		if code != 2 {
			t.Fatalf("exit code = %d, want 2", code)
		}
		if stderr.String() != usage {
			t.Errorf("stderr = %q, want usage message %q", stderr.String(), usage)
		}
		if stdout.String() != "" {
			t.Errorf("stdout = %q, want empty", stdout.String())
		}
	})
}
