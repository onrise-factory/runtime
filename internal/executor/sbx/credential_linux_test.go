//go:build linux

package sbx

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/onrise-factory/runtime/internal/blob/fs"
	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

func watchCredential(t *testing.T, path string) func() {
	t.Helper()
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := unix.Close(fd); err != nil {
			t.Error(err)
		}
	})
	if _, err := unix.InotifyAddWatch(fd, path, unix.IN_OPEN|unix.IN_ACCESS); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		buf := make([]byte, 4096)
		for {
			n, err := unix.Read(fd, buf)
			if n > 0 {
				t.Fatalf("runtime opened or accessed forwarded credential file: %d inotify bytes", n)
			}
			if errors.Is(err, unix.EAGAIN) {
				return
			}
			if err != nil {
				t.Fatalf("read credential watch: %v", err)
			}
		}
	}
}

func TestRunStreamsAndForwardsCredentials(t *testing.T) {
	log, _ := fake(t)
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	ctx := context.Background()
	if err := store.WithTx(ctx, func(tx core.StoreTx) error {
		if err := tx.CreateRun(ctx, core.Run{ID: "run-stream", Factory: "test", CreatedAt: time.Now()}); err != nil {
			return err
		}
		return tx.RecordAttemptIntent(ctx, "run-stream", core.Attempt{ID: "attempt-stream", StartedAt: time.Now()})
	}); err != nil {
		t.Fatal(err)
	}
	blobs, err := fs.New(fs.WithRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_SBX_STREAM", "1")
	t.Setenv("CODEX_HOME", "/guest/codex")
	credential := filepath.Join(t.TempDir(), "forwarded-credential")
	if err := os.WriteFile(credential, []byte("secret-sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_SBX_CREDENTIAL", credential)
	e, err := New(blobs, store, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkCredential := watchCredential(t, credential)
	input := core.StepInput{RunID: "run-stream", StepID: "run_agent", AttemptID: "attempt-stream", WorkDir: t.TempDir(), Args: []string{"codex"}}
	done := make(chan error, 1)
	go func() { _, err := e.Run(ctx, input); done <- err }()
	agentLoggedDeadline := time.Now().Add(5 * time.Second)
	for {
		logged := false
		for _, argv := range calls(t, log) {
			if len(argv) > 2 && argv[0] == "exec" && argv[2] != "sh" {
				logged = true
				break
			}
		}
		if logged {
			break
		}
		if time.Now().After(agentLoggedDeadline) {
			t.Fatal("agent exec call not logged within 5s")
		}
		time.Sleep(10 * time.Millisecond)
	}
	start := time.Now()
	key := "runs/run-stream/steps/run_agent/attempts/attempt-stream/transcript.jsonl"
	for {
		r, err := blobs.Get(ctx, key)
		if err == nil {
			data, readErr := io.ReadAll(r)
			_ = r.Close()
			if readErr != nil {
				t.Fatal(readErr)
			}
			if string(data) == "{\"type\":\"message\"}\n" {
				break
			}
		}
		if time.Since(start) >= 2*time.Second {
			t.Fatal("complete line not visible within 2s")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	checkCredential()
	all := calls(t, log)
	call := findAgentCall(all, "codex")
	if call == nil {
		t.Fatalf("codex env missing: %v", all)
	}
	if len(call) < 3 || call[1] != "-e" || call[2] != "CODEX_HOME=/guest/codex" {
		t.Fatalf("codex call = %v, want -e CODEX_HOME=/guest/codex at indices 1-2", call)
	}
	idx := -1
	for i, a := range call {
		if a == "codex" {
			idx = i
			break
		}
	}
	wantEnvPrefix := []string{"env", "-u", "GH_TOKEN", "-u", "GITHUB_TOKEN"}
	if idx < len(wantEnvPrefix) || strings.Join(call[idx-len(wantEnvPrefix):idx], "|") != strings.Join(wantEnvPrefix, "|") {
		t.Fatalf("codex call = %v, want %v immediately before \"codex\"", call, wantEnvPrefix)
	}
	if strings.Contains(strings.Join(all[1], " "), credential) {
		t.Fatal("credential path passed to sbx")
	}
}
