package ledger_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/onrise-factory/runtime/internal/ledger"
)

func TestBuildAndSign_RecordExcludesTranscriptContentAndStaysUnder64KB(t *testing.T) {
	transcript, err := os.ReadFile("testdata/transcript.jsonl")
	if err != nil {
		t.Fatalf("read transcript fixture: %v", err)
	}
	sum := sha256.Sum256(transcript)
	digest := hex.EncodeToString(sum[:])
	pullRequest := "https://github.com/acme/widget/pull/" + digest[:8]

	// The check's command and the change's pull request reference the
	// transcript only by its digest, never its content — as every
	// field of Input does: checks, approvals and changeRefs carry
	// identifiers, timestamps, exit codes and digests, not free text.
	in := baseValidInput()
	in.Checks[0].Command = "go test ./... # transcript-sha256:" + digest
	in.ChangeRefs.PullRequest = &pullRequest

	stmt, err := ledger.Build(in)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	env, err := ledger.Sign(context.Background(), deterministicSigner("size-key"), stmt)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}

	envJSON, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	if len(envJSON) >= 64*1024 {
		t.Errorf("envelope is %d bytes, want < 64 KiB", len(envJSON))
	}

	payload, err := base64.StdEncoding.DecodeString(env.Payload)
	if err != nil {
		t.Fatalf("decode payload: %v", err)
	}

	scanner := bufio.NewScanner(bytes.NewReader(transcript))
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			continue
		}
		if strings.Contains(string(payload), line) {
			t.Errorf("decoded statement contains a transcript line verbatim: %q", line)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("scan transcript fixture: %v", err)
	}
}
