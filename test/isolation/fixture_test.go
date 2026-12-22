package isolation

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"text/template"

	"github.com/onrise-factory/runtime/internal/csfs"
	"github.com/onrise-factory/runtime/internal/csfs/templates"
	"github.com/onrise-factory/runtime/internal/worktree"
)

// runGit runs a fixed, test-owned git command against dir, failing the
// test on any error.
func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...) //nolint:gosec // fixed test-owned git commands
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

// gitOutput runs a fixed, test-owned git command and returns its
// trimmed stdout, failing the test on any error.
func gitOutput(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...) //nolint:gosec // fixed test-owned git commands
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// buildFixture renders internal/csfs/templates into a fresh git
// repository under t.TempDir(), commits it, and loads it as a
// csfs.Factory against home. It mirrors
// internal/executor/srt/sample_test.go's sampleFixture, minus that
// function's own home/work directory setup (runLevel, slice 8, owns
// that instead, since the params a fixture needs depend on it).
func buildFixture(t *testing.T, home string) (source string, factory csfs.Factory) {
	t.Helper()
	source = filepath.Join(t.TempDir(), "source")
	if err := os.MkdirAll(source, 0700); err != nil {
		t.Fatal(err)
	}
	for _, entry := range templates.Files {
		data, err := templates.FS.ReadFile(entry.Src)
		if err != nil {
			t.Fatal(err)
		}
		if entry.Dest == "software-factory.yaml" {
			parsed, err := template.New("isolation").Parse(string(data))
			if err != nil {
				t.Fatal(err)
			}
			var rendered bytes.Buffer
			if err := parsed.Execute(&rendered, struct {
				Owner, Name string
				FromOrigin  bool
			}{"fixture", "isolation", true}); err != nil {
				t.Fatal(err)
			}
			data = rendered.Bytes()
		}
		target := filepath.Join(source, entry.Dest)
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, source, "init")
	runGit(t, source, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "add", ".")
	runGit(t, source, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-m", "fixture")

	factory, verrs, unsupported, err := csfs.Load(source, home)
	if err != nil || len(verrs) > 0 || len(unsupported) > 0 {
		t.Fatalf("fixture load: %v, %v, %v", err, verrs, unsupported)
	}
	return source, factory
}

// writeOtherRunWorktree creates a second run's worktree ("isolation-other")
// off source's current HEAD and writes a fixture-marker file directly
// into it — this is the file worktree/settings.go's DenyRead on the
// whole worktrees directory (srt/settings.go's WriteSettings) is meant
// to catch, and what level 2 never mounts at all.
func writeOtherRunWorktree(t *testing.T, manager *worktree.Manager, home, source string) string {
	t.Helper()
	head := gitOutput(t, source, "rev-parse", "HEAD")
	if _, err := manager.Create(context.Background(), "isolation-other", head); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "worktrees", "isolation-other")
	marker := filepath.Join(dir, "case.txt")
	if err := os.WriteFile(marker, []byte("fixture-marker"), 0600); err != nil {
		t.Fatal(err)
	}
	return marker
}

// writeProbeFiles copies testdata/probe.sh into dir and writes
// isolation-params.env next to it: one KEY='value' assignment per line,
// sorted for determinism, single-quoted with any embedded single quote
// escaped. dir is the source repository, and this must run before its
// commit: the pipeline resets the worktree before the first stage
// (internal/pipeline/executor.go's StepPrepareWorktree), so an untracked
// file placed only in the worktree would be lost before the probe ever
// ran.
func writeProbeFiles(t *testing.T, dir string, params map[string]string) (probePath string) {
	t.Helper()
	data, err := os.ReadFile("testdata/probe.sh")
	if err != nil {
		t.Fatal(err)
	}
	probePath = filepath.Join(dir, "probe.sh")
	if err := os.WriteFile(probePath, data, 0o700); err != nil { //nolint:gosec // test-owned disposable executable, copied verbatim from testdata
		t.Fatal(err)
	}

	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k)
		b.WriteString("=")
		b.WriteString(shQuote(params[k]))
		b.WriteString("\n")
	}
	if err := os.WriteFile(filepath.Join(dir, "isolation-params.env"), []byte(b.String()), 0600); err != nil {
		t.Fatal(err)
	}
	return probePath
}

func TestBuildFixture_FactoryLoadsWithTwoStages(t *testing.T) {
	home := t.TempDir()
	_, factory := buildFixture(t, home)
	if len(factory.Pipeline.Stages) != 2 {
		t.Fatalf("stage count: %d, want 2", len(factory.Pipeline.Stages))
	}
	if factory.Pipeline.Stages[0].Name != "draft" || factory.Pipeline.Stages[1].Name != "review" {
		t.Fatalf("stage order: %+v", factory.Pipeline.Stages)
	}
}

func TestWriteOtherRunWorktree_MarkerFileReadableOnHost(t *testing.T) {
	home := t.TempDir()
	source, _ := buildFixture(t, home)
	manager, err := worktree.New(source, worktree.WithRoot(home))
	if err != nil {
		t.Fatal(err)
	}
	marker := writeOtherRunWorktree(t, manager, home, source)
	data, err := os.ReadFile(marker) //nolint:gosec // marker is this test's own disposable fixture path
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "fixture-marker") {
		t.Fatalf("marker file content = %q, want it to contain fixture-marker", data)
	}
}

func TestWriteProbeFiles_WritesExecutableProbeAndParams(t *testing.T) {
	dir := t.TempDir()
	probePath := writeProbeFiles(t, dir, map[string]string{"ALLOWED_URL": "https://example.com/", "RESULT_FILE": "it's a test"})

	info, err := os.Stat(probePath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&0o100 == 0 {
		t.Fatalf("probe.sh is not executable: mode %v", info.Mode())
	}

	data, err := os.ReadFile(filepath.Join(dir, "isolation-params.env")) //nolint:gosec // dir is this test's own t.TempDir()
	if err != nil {
		t.Fatal(err)
	}
	want := "ALLOWED_URL='https://example.com/'\nRESULT_FILE='it'\\''s a test'\n"
	if string(data) != want {
		t.Fatalf("params env = %q, want %q", data, want)
	}
}
