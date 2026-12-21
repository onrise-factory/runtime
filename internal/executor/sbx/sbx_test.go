package sbx

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/core"
	"github.com/onrise-factory/runtime/internal/store/sqlite"
)

func fake(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "sbx")
	out, err := exec.Command("go", "build", "-o", bin, "./testdata/fakesbx").CombinedOutput()
	if err != nil {
		t.Fatalf("build fake: %v: %s", err, out)
	}
	t.Setenv("PATH", dir)
	log := filepath.Join(dir, "calls.jsonl")
	t.Setenv("FAKE_SBX_LOG", log)
	return log
}

func calls(t *testing.T, path string) [][]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var result [][]string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var args []string
		if err := json.Unmarshal([]byte(line), &args); err != nil {
			t.Fatal(err)
		}
		result = append(result, args)
	}
	return result
}

func TestRunSandboxLifecycle(t *testing.T) {
	log := fake(t)
	store, err := sqlite.Open(context.Background(), sqlite.WithRoot(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.WithTx(context.Background(), func(tx core.StoreTx) error {
		if err := tx.CreateRun(context.Background(), core.Run{ID: "Run-1", Factory: "test", CreatedAt: time.Now()}); err != nil {
			return err
		}
		return tx.RecordAttemptIntent(context.Background(), "Run-1", core.Attempt{ID: "Attempt-1", StartedAt: time.Now()})
	}); err != nil {
		t.Fatal(err)
	}
	e, err := New(nil, store, []string{"api.anthropic.com"})
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	got, err := e.Run(context.Background(), core.StepInput{RunID: "Run-1", StepID: "run_agent", AttemptID: "Attempt-1", WorkDir: work})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != core.StepSucceeded {
		t.Fatalf("status %s", got.Status)
	}
	argv := calls(t, log)
	if len(argv) != 4 {
		t.Fatalf("calls: %v", argv)
	}
	want := [][]string{{"run", "claude", work, "--detach", "--name", "onrise-run-1-attempt-1", "--skills", "off"}, {"policy", "allow", "network", "api.anthropic.com", "--sandbox", "onrise-run-1-attempt-1"}, {"exec", "onrise-run-1-attempt-1", "claude", "-p", "--output-format", "stream-json", "--verbose"}, {"rm", "--force", "onrise-run-1-attempt-1"}}
	for i := range want {
		if strings.Join(argv[i], "|") != strings.Join(want[i], "|") {
			t.Errorf("call %d = %v, want %v", i, argv[i], want[i])
		}
	}
	if _, err := os.Stat(filepath.Join(work, "written-by-guest")); err != nil {
		t.Fatal(err)
	}
	before := len(argv)
	_, err = e.Run(context.Background(), core.StepInput{RunID: "run/1", AttemptID: "attempt-2", WorkDir: work})
	if err == nil {
		t.Fatal("accepted invalid ID")
	}
	if n := len(calls(t, log)); n != before {
		t.Fatalf("invalid ID called sbx %d times", n-before)
	}
}
