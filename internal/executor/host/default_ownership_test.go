package host_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/executor/host"
	"github.com/onrise-factory/runtime/internal/ownership"
)

// TestRun_WithOwnershipRootActivatesFencedLaunchWithNoExplicitPermit is
// Factory #100's own default-no-flag activation for the host executor:
// unlike every existing fenced_test.go case, this Run call never
// supplies host.WithFencedLaunch at all. WithOwnershipRoot alone must be
// enough for Run to mint this attempt's own generation and nonce, launch
// through the same fenced path, and -- on the agent's own clean exit --
// durably record verified cleanup, exactly as the Definition of Done for
// #100 requires the real pipeline launch path to do by default.
func TestRun_WithOwnershipRootActivatesFencedLaunchWithNoExplicitPermit(t *testing.T) {
	root := t.TempDir()
	script := writeScript(t, fakeScript{Lines: []string{`{"type":"result","is_error":false}`}})
	blobs := newFakeBlobStore()
	e := host.New(blobs, host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+script)), host.WithOwnershipRoot(root))
	input := core.StepInput{WorkDir: t.TempDir(), Prompt: "default ownership", RunID: "r", StepID: "s", AttemptID: "a"}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	result, err := e.Run(ctx, input)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Status != core.StepSucceeded {
		t.Fatalf("status: %s", result.Status)
	}

	dir := ownership.AttemptDir(root, "a")
	lock, err := ownership.Acquire(ctx, dir)
	if err != nil {
		t.Fatalf("no ownership record minted by default: %v", err)
	}
	defer func() { _ = lock.Close() }()
	record, err := lock.Read()
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if record.Attempt != "a" || record.Generation == 0 || record.Nonce == "" {
		t.Fatalf("record not minted for this attempt: %+v", record)
	}
	if record.Phase != ownership.Complete {
		t.Fatalf("phase = %q, want %q (verified cleanup never recorded)", record.Phase, ownership.Complete)
	}
}

// TestRun_WithFencedLaunchOverridesOwnershipRoot proves the explicit,
// deterministic permit a test needs still wins when both options are
// given, so WithOwnershipRoot's default minting never second-guesses an
// explicit WithFencedLaunch caller.
func TestRun_WithFencedLaunchOverridesOwnershipRoot(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(t.TempDir(), "a")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	script := writeScript(t, fakeScript{Lines: []string{`{"type":"result","is_error":false}`}})
	blobs := newFakeBlobStore()
	e := host.New(blobs, host.WithClaudePath(fakeClaudeBin), host.WithEnv(baseEnv("FAKECLAUDE_SCRIPT="+script)),
		host.WithOwnershipRoot(root),
		host.WithFencedLaunch(dir, ownership.Record{Attempt: "a", Generation: 1, Nonce: "n"}, trustedFencedProbe))
	input := core.StepInput{WorkDir: t.TempDir(), Prompt: "override", RunID: "r", StepID: "s", AttemptID: "a"}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := e.Run(ctx, input); err != nil {
		t.Fatalf("Run: %v", err)
	}
	lock, err := ownership.Acquire(ctx, dir)
	if err != nil {
		t.Fatalf("explicit dir unused: %v", err)
	}
	defer func() { _ = lock.Close() }()
	record, err := lock.Read()
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if record.Generation != 1 || record.Nonce != "n" {
		t.Fatalf("explicit permit overridden by default minting: %+v", record)
	}
	if _, err := ownership.Acquire(ctx, ownership.AttemptDir(root, "a")); err == nil {
		t.Fatal("default ownership root also minted a record; want it unused when WithFencedLaunch is given")
	}
}
