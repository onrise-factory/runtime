package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onrise-factory/runtime/internal/csfs"
)

func initGitRepo(t *testing.T, dir string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	run := func(args ...string) {
		cmd := exec.Command("git", args...) //nolint:gosec // test-only: fixed args, dir is t.TempDir()
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
}

func setOrigin(t *testing.T, dir, url string) {
	t.Helper()
	cmd := exec.Command("git", "remote", "add", "origin", url) //nolint:gosec // test-only: fixed args, dir/url come from the test table
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git remote add: %v\n%s", err, out)
	}
}

func TestRun_Init_RepositoriesFromOrigin(t *testing.T) {
	tests := []struct {
		name      string
		originURL string
		noOrigin  bool
		wantOwner string
		wantName  string
		wantOK    bool
	}{
		{name: "SSHWithGit", originURL: "git@github.com:acme/repo.git", wantOwner: "acme", wantName: "repo", wantOK: true},
		{name: "SSHWithoutGit", originURL: "git@github.com:acme/repo", wantOwner: "acme", wantName: "repo", wantOK: true},
		{name: "HTTPSWithGit", originURL: "https://github.com/acme/repo.git", wantOwner: "acme", wantName: "repo", wantOK: true},
		{name: "HTTPSWithoutGit", originURL: "https://github.com/acme/repo", wantOwner: "acme", wantName: "repo", wantOK: true},
		{name: "NoOrigin", noOrigin: true, wantOK: false},
		{name: "NonGitHubHost", originURL: "git@gitlab.com:acme/repo.git", wantOK: false},
		{name: "InvalidOwnerCharacters", originURL: "git@github.com:ac me/repo.git", wantOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			initGitRepo(t, dir)
			if !tt.noOrigin {
				setOrigin(t, dir, tt.originURL)
			}

			owner, name, ok := repoFromOrigin(dir)
			if ok != tt.wantOK {
				t.Fatalf("ok = %v, want %v (owner=%q name=%q)", ok, tt.wantOK, owner, name)
			}
			if ok && (owner != tt.wantOwner || name != tt.wantName) {
				t.Errorf("owner, name = %q, %q, want %q, %q", owner, name, tt.wantOwner, tt.wantName)
			}
		})
	}
}

func TestFindGitRoot_WalksUpToDotGit(t *testing.T) {
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "a", "b", "c"), 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.Mkdir(filepath.Join(base, "a", ".git"), 0o750); err != nil {
		t.Fatalf("Mkdir .git: %v", err)
	}

	root, found, err := findGitRoot(filepath.Join(base, "a", "b", "c"))
	if err != nil {
		t.Fatalf("findGitRoot: %v", err)
	}
	if !found {
		t.Fatal("found = false, want true")
	}
	wantRoot, err := filepath.Abs(filepath.Join(base, "a"))
	if err != nil {
		t.Fatalf("Abs: %v", err)
	}
	if root != wantRoot {
		t.Errorf("root = %q, want %q", root, wantRoot)
	}
}

func TestFindGitRoot_WalksUpToDotGitFile(t *testing.T) {
	base := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "a", "b", "c"), 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(base, "a", ".git"), []byte("gitdir: ../somewhere\n"), 0o600); err != nil {
		t.Fatalf("WriteFile .git: %v", err)
	}

	root, found, err := findGitRoot(filepath.Join(base, "a", "b", "c"))
	if err != nil {
		t.Fatalf("findGitRoot: %v", err)
	}
	if !found {
		t.Fatal("found = false, want true")
	}
	wantRoot, err := filepath.Abs(filepath.Join(base, "a"))
	if err != nil {
		t.Fatalf("Abs: %v", err)
	}
	if root != wantRoot {
		t.Errorf("root = %q, want %q", root, wantRoot)
	}
}

func TestFindGitRoot_NoGitReturnsFalse(t *testing.T) {
	dir := t.TempDir()

	root, found, err := findGitRoot(dir)
	if err != nil {
		t.Fatalf("findGitRoot: %v", err)
	}
	if found {
		t.Fatal("found = true, want false")
	}
	if root != "" {
		t.Errorf("root = %q, want empty", root)
	}
}

var wantInitStdout = []string{
	"software-factory.yaml",
	"agents/lead/agent.md",
	"stages/draft.md",
	"stages/review.md",
}

func TestRun_Init_WritesFilesAndPrintsThem(t *testing.T) {
	dir := t.TempDir()
	initGitRepo(t, dir)
	t.Chdir(dir)

	var stdout, stderr bytes.Buffer
	code := run([]string{"init"}, &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
	}
	if stderr.String() != "" {
		t.Errorf("stderr = %q, want empty", stderr.String())
	}

	wantRoot, err := filepath.Abs(dir)
	if err != nil {
		t.Fatalf("Abs: %v", err)
	}
	lines := strings.Split(strings.TrimRight(stdout.String(), "\n"), "\n")
	wantLines := append([]string{wantRoot}, wantInitStdout...)
	wantLines = append(wantLines, "holdout suites go in ONRISE_HOME/scenarios/sample-factory/")
	if len(lines) != len(wantLines) {
		t.Fatalf("stdout lines = %v, want %v", lines, wantLines)
	}
	for i, want := range wantLines {
		if lines[i] != want {
			t.Errorf("stdout line %d = %q, want %q", i, lines[i], want)
		}
	}

	for _, rel := range wantInitStdout {
		if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
			t.Errorf("stat %s: %v", rel, err)
		}
	}
}

func TestRun_Init_FromSubdirectoryWritesAtRoot(t *testing.T) {
	dir := t.TempDir()
	initGitRepo(t, dir)
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o750); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	t.Chdir(sub)

	var stdout, stderr bytes.Buffer
	code := run([]string{"init"}, &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
	}

	wantRoot, err := filepath.Abs(dir)
	if err != nil {
		t.Fatalf("Abs: %v", err)
	}
	lines := strings.Split(strings.TrimRight(stdout.String(), "\n"), "\n")
	if len(lines) == 0 || lines[0] != wantRoot {
		t.Fatalf("stdout root line = %v, want first line %q", lines, wantRoot)
	}

	for _, rel := range wantInitStdout {
		if _, err := os.Stat(filepath.Join(dir, rel)); err != nil {
			t.Errorf("stat %s at root: %v", rel, err)
		}
		if _, err := os.Stat(filepath.Join(sub, rel)); err == nil {
			t.Errorf("%s unexpectedly written under subdirectory", rel)
		}
	}
}

func TestRun_Init_RepositoriesWrittenAndValid(t *testing.T) {
	tests := []struct {
		name       string
		originURL  string
		noOrigin   bool
		wantOwner  string
		wantName   string
		wantGithub bool
	}{
		{name: "SSHWithGit", originURL: "git@github.com:acme/repo.git", wantOwner: "acme", wantName: "repo", wantGithub: true},
		{name: "SSHWithoutGit", originURL: "git@github.com:acme/repo", wantOwner: "acme", wantName: "repo", wantGithub: true},
		{name: "HTTPSWithGit", originURL: "https://github.com/acme/repo.git", wantOwner: "acme", wantName: "repo", wantGithub: true},
		{name: "HTTPSWithoutGit", originURL: "https://github.com/acme/repo", wantOwner: "acme", wantName: "repo", wantGithub: true},
		{name: "NoOrigin", noOrigin: true, wantOwner: "your-org", wantName: "your-repo"},
		{name: "NonGitHubHost", originURL: "git@gitlab.com:acme/repo.git", wantOwner: "your-org", wantName: "your-repo"},
		{name: "InvalidOwnerCharacters", originURL: "git@github.com:ac me/repo.git", wantOwner: "your-org", wantName: "your-repo"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			initGitRepo(t, dir)
			if !tt.noOrigin {
				setOrigin(t, dir, tt.originURL)
			}
			t.Chdir(dir)
			t.Setenv("ONRISE_HOME", t.TempDir())

			var stdout, stderr bytes.Buffer
			if code := run([]string{"init"}, &stdout, &stderr); code != 0 {
				t.Fatalf("init exit code = %d, want 0 (stderr=%q)", code, stderr.String())
			}

			factory, err := os.ReadFile(filepath.Join(dir, "software-factory.yaml"))
			if err != nil {
				t.Fatalf("ReadFile: %v", err)
			}
			got := string(factory)
			if !strings.Contains(got, "owner: "+tt.wantOwner) || !strings.Contains(got, "name: "+tt.wantName) {
				t.Errorf("software-factory.yaml = %q, want owner %q and name %q", got, tt.wantOwner, tt.wantName)
			}
			if !tt.wantGithub && !strings.Contains(got, "# replace with your GitHub owner/repo") {
				t.Errorf("software-factory.yaml = %q, want replace-me comment", got)
			}
			if tt.wantGithub && strings.Contains(got, "# replace with your GitHub owner/repo") {
				t.Errorf("software-factory.yaml = %q, want no replace-me comment", got)
			}

			stdout.Reset()
			stderr.Reset()
			if code := run([]string{"validate", dir}, &stdout, &stderr); code != 0 {
				t.Errorf("validate exit code = %d, want 0 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
			}
		})
	}
}

func TestRun_Init_GeneratedTreeValidates(t *testing.T) {
	dir := t.TempDir()
	initGitRepo(t, dir)
	t.Chdir(dir)
	t.Setenv("ONRISE_HOME", t.TempDir())

	var initOut, initErr bytes.Buffer
	if code := run([]string{"init"}, &initOut, &initErr); code != 0 {
		t.Fatalf("init exit code = %d, want 0 (stderr=%q)", code, initErr.String())
	}

	var stdout, stderr bytes.Buffer
	code := run([]string{"validate", dir}, &stdout, &stderr)

	if code != 0 {
		t.Fatalf("validate exit code = %d, want 0 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
	}
	if strings.Contains(stdout.String(), "unsupported:") {
		t.Errorf("stdout = %q, want no unsupported: line", stdout.String())
	}
}

func TestRun_Init_SamplePipelineShape(t *testing.T) {
	dir := t.TempDir()
	initGitRepo(t, dir)
	t.Chdir(dir)
	onriseHome := t.TempDir()
	t.Setenv("ONRISE_HOME", onriseHome)

	var initOut, initErr bytes.Buffer
	if code := run([]string{"init"}, &initOut, &initErr); code != 0 {
		t.Fatalf("init exit code = %d, want 0 (stderr=%q)", code, initErr.String())
	}

	factory, errs, unsupported, err := csfs.Load(dir, onriseHome)
	if err != nil {
		t.Fatalf("csfs.Load: %v", err)
	}
	if len(errs) > 0 {
		t.Fatalf("csfs.Load errs = %v, want none", errs)
	}
	if len(unsupported) > 0 {
		t.Fatalf("csfs.Load unsupported = %v, want none", unsupported)
	}

	wantStages := []string{"draft", "review"}
	if len(factory.Pipeline.Stages) != len(wantStages) {
		t.Fatalf("stages = %+v, want %d stages named %v", factory.Pipeline.Stages, len(wantStages), wantStages)
	}
	for i, want := range wantStages {
		if factory.Pipeline.Stages[i].Name != want {
			t.Errorf("stage %d name = %q, want %q", i, factory.Pipeline.Stages[i].Name, want)
		}
	}

	if factory.Pipeline.LeadAgent.Harness.Type != "claude-code" {
		t.Errorf("LeadAgent.Harness.Type = %q, want %q", factory.Pipeline.LeadAgent.Harness.Type, "claude-code")
	}

	raw, err := os.ReadFile(filepath.Join(dir, "software-factory.yaml"))
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "to:") {
			continue
		}
		if strings.Contains(trimmed, "[") || strings.Contains(trimmed, "{") {
			t.Errorf("to: line %q looks like a list/map form, want a bare string", trimmed)
		}
	}
}

func TestRun_Init_FilesUseLFAndTrailingNewline(t *testing.T) {
	dir := t.TempDir()
	initGitRepo(t, dir)
	t.Chdir(dir)

	var stdout, stderr bytes.Buffer
	if code := run([]string{"init"}, &stdout, &stderr); code != 0 {
		t.Fatalf("init exit code = %d, want 0 (stderr=%q)", code, stderr.String())
	}

	for _, rel := range wantInitStdout {
		data, err := os.ReadFile(filepath.Join(dir, rel))
		if err != nil {
			t.Fatalf("ReadFile %s: %v", rel, err)
		}
		if bytes.Contains(data, []byte("\r")) {
			t.Errorf("%s contains a \\r byte, want LF-only", rel)
		}
		if len(data) == 0 || data[len(data)-1] != '\n' {
			t.Errorf("%s does not end with a trailing newline", rel)
		}
	}
}

func TestRun_Init_PrintsScenarioLocationNoScenariosDir(t *testing.T) {
	dir := t.TempDir()
	initGitRepo(t, dir)
	t.Chdir(dir)

	var stdout, stderr bytes.Buffer
	if code := run([]string{"init"}, &stdout, &stderr); code != 0 {
		t.Fatalf("init exit code = %d, want 0 (stderr=%q)", code, stderr.String())
	}

	if !strings.Contains(stdout.String(), "ONRISE_HOME/scenarios/sample-factory/") {
		t.Errorf("stdout = %q, want it to contain ONRISE_HOME/scenarios/sample-factory/", stdout.String())
	}

	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == "scenarios" {
			t.Errorf("found a scenarios directory at %s, want none", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir: %v", err)
	}
}
