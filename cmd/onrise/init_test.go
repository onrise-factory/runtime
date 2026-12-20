package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onrise-factory/runtime/internal/csfs"
	yaml "go.yaml.in/yaml/v3"
)

// hashTree returns a sha256 digest per regular file under root, keyed
// by its path relative to root, so a test can assert that a set of
// files is byte-for-byte unchanged across an operation.
func hashTree(t *testing.T, root string) map[string][32]byte {
	t.Helper()
	sums := map[string][32]byte{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			sums[path] = sha256.Sum256([]byte("symlink:" + target))
			return nil
		}
		data, err := os.ReadFile(path) //nolint:gosec // path comes from this test's own WalkDir over a t.TempDir() tree
		if err != nil {
			return err
		}
		sums[path] = sha256.Sum256(data)
		return nil
	})
	if err != nil {
		t.Fatalf("hashTree: %v", err)
	}
	return sums
}

// isolateGitEnv points every git process this test (directly, or via
// initGitRepo/setOrigin) starts away from the machine's real HOME, so
// a developer's own global or system git config, such as a
// url.<...>.insteadOf rewrite rule, can never change what a test
// observes. It returns the temp HOME it set, so a test can still
// write its own file there (e.g. a hostile $HOME/.gitconfig, to prove
// this isolation ignores it). Git config lookup order, narrowest
// first, is local repo config, global ($HOME/.gitconfig or
// $XDG_CONFIG_HOME/git/config), then system (/etc/gitconfig);
// GIT_CONFIG_GLOBAL replaces the global step with a known-empty file
// and GIT_CONFIG_NOSYSTEM skips the system step outright, so only the
// per-test repo's own local config (set directly by setOrigin, never
// through a file on disk) can affect a test.
func isolateGitEnv(t *testing.T) string {
	t.Helper()

	home := t.TempDir()
	t.Setenv("HOME", home)

	emptyConfig := filepath.Join(home, ".empty-gitconfig")
	if err := os.WriteFile(emptyConfig, nil, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", emptyConfig)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	unsetEnvForTest(t, "GIT_DIR")
	unsetEnvForTest(t, "GIT_WORK_TREE")

	return home
}

// unsetEnvForTest unsets key for the process, restoring whatever
// value (or absence) it had once the test ends. t.Setenv has no
// unset counterpart, so this uses os.Unsetenv directly with its own
// t.Cleanup.
func unsetEnvForTest(t *testing.T, key string) {
	t.Helper()
	prev, had := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatalf("Unsetenv %s: %v", key, err)
	}
	t.Cleanup(func() {
		if had {
			_ = os.Setenv(key, prev)
		} else {
			_ = os.Unsetenv(key)
		}
	})
}

func initGitRepo(t *testing.T, dir string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	isolateGitEnv(t)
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
		// A host-confusion suffix: not the literal github.com host
		// the SSH regexp anchors on.
		{name: "SSHHostConfusionSuffix", originURL: "git@github.com.evil.com:acme/repo.git", wantOK: false},
		{name: "HTTPSHostConfusionSuffix", originURL: "https://github.com.evil.com/acme/repo", wantOK: false},
		// A port suffix changes the host:port pair the HTTPS regexp
		// anchors on; design.md only documents the bare host.
		{name: "HTTPSWithPort", originURL: "https://github.com:8443/acme/repo.git", wantOK: false},
		// A trailing slash folds into the name capture group, which
		// then fails the GitHub-character check ("repo/" contains
		// "/"), falling back to the placeholder rather than silently
		// using "repo/" as the name.
		{name: "HTTPSTrailingSlash", originURL: "https://github.com/acme/repo/", wantOK: false},
		// The ssh:// scheme form isn't one of the two forms
		// design.md documents (SSH scp-like, or bare HTTPS).
		{name: "SSHSchemeForm", originURL: "ssh://git@github.com/acme/repo.git", wantOK: false},
		// Embedded userinfo isn't part of either documented form.
		{name: "HTTPSWithUserinfo", originURL: "https://user@github.com/acme/repo.git", wantOK: false},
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

			factory, err := os.ReadFile(filepath.Join(dir, "software-factory.yaml")) //nolint:gosec // dir is this test's own t.TempDir() tree, not external input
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

	raw, err := os.ReadFile(filepath.Join(dir, "software-factory.yaml")) //nolint:gosec // dir is this test's own t.TempDir() tree, not external input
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

	// csfs.Load's Stages only ever holds the single chain it managed
	// to walk (mapStagesInPathOrder stops silently at a cycle or a
	// repeated name), so the stage-name check above alone cannot tell
	// "start -> draft -> review -> end" apart from, say,
	// "start -> draft -> review -> draft" (a cycle) or a chain that
	// never reaches "end". Reading the raw to: edges directly closes
	// that gap.
	var doc struct {
		Pipeline struct {
			Start struct {
				To string `yaml:"to"`
			} `yaml:"start"`
			Stages map[string]struct {
				To string `yaml:"to"`
			} `yaml:"stages"`
		} `yaml:"pipeline"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("yaml.Unmarshal: %v", err)
	}
	if doc.Pipeline.Start.To != "draft" {
		t.Errorf("pipeline.start.to = %q, want %q", doc.Pipeline.Start.To, "draft")
	}
	if got := doc.Pipeline.Stages["draft"].To; got != "review" {
		t.Errorf("pipeline.stages.draft.to = %q, want %q", got, "review")
	}
	if got := doc.Pipeline.Stages["review"].To; got != "end" {
		t.Errorf("pipeline.stages.review.to = %q, want %q", got, "end")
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
		data, err := os.ReadFile(filepath.Join(dir, rel)) //nolint:gosec // dir is this test's own t.TempDir() tree, rel is one of wantInitStdout's fixed entries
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

func TestRun_Init_OutsideGitRepoExitsTwo(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	var stdout, stderr bytes.Buffer
	code := run([]string{"init"}, &stdout, &stderr)

	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if stderr.String() != "not inside a git repository\n" {
		t.Errorf("stderr = %q, want %q", stderr.String(), "not inside a git repository\n")
	}
	if stdout.String() != "" {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("dir = %v, want no file written", entries)
	}
}

func TestRun_Init_ExistingFileExitsOneNoChange(t *testing.T) {
	dir := t.TempDir()
	initGitRepo(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "software-factory.yaml"), []byte("pre-existing content\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	t.Chdir(dir)

	before := hashTree(t, dir)

	var stdout, stderr bytes.Buffer
	code := run([]string{"init"}, &stdout, &stderr)

	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stdout=%q)", code, stdout.String())
	}
	want := "software-factory.yaml already exists (use --force to overwrite)\n"
	if stderr.String() != want {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
	}

	after := hashTree(t, dir)
	if len(before) != len(after) {
		t.Fatalf("tree gained or lost files: before=%d after=%d", len(before), len(after))
	}
	for path, sum := range before {
		if after[path] != sum {
			t.Errorf("%s changed", path)
		}
	}
}

// TestRun_Init_ExistingLastTargetExitsOneNoChange puts the conflict on
// the LAST target in write order (stages/review.md), not the first:
// an implementation that writes targets as it goes, discovering a
// conflict only when it reaches it, would have already created the
// three earlier files by the time this one test runs; this proves
// every target is checked before any of them is written.
func TestRun_Init_ExistingLastTargetExitsOneNoChange(t *testing.T) {
	dir := t.TempDir()
	initGitRepo(t, dir)
	if err := os.MkdirAll(filepath.Join(dir, "stages"), 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stages", "review.md"), []byte("pre-existing content\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	t.Chdir(dir)

	before := hashTree(t, dir)

	var stdout, stderr bytes.Buffer
	code := run([]string{"init"}, &stdout, &stderr)

	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stdout=%q)", code, stdout.String())
	}
	want := "stages/review.md already exists (use --force to overwrite)\n"
	if stderr.String() != want {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
	}

	for _, rel := range []string{"software-factory.yaml", "agents/lead/agent.md", "stages/draft.md"} {
		if _, err := os.Stat(filepath.Join(dir, rel)); err == nil {
			t.Errorf("%s was created despite the later conflict on stages/review.md", rel)
		} else if !os.IsNotExist(err) {
			t.Errorf("stat %s: %v", rel, err)
		}
	}

	after := hashTree(t, dir)
	if len(before) != len(after) {
		t.Fatalf("tree gained or lost files: before=%d after=%d", len(before), len(after))
	}
	for path, sum := range before {
		if after[path] != sum {
			t.Errorf("%s changed", path)
		}
	}
}

func TestRun_Init_ForceOverwritesOnlyTemplateFiles(t *testing.T) {
	dir := t.TempDir()
	initGitRepo(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "software-factory.yaml"), []byte("pre-existing content\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	readmePath := filepath.Join(dir, "README.md")
	if err := os.WriteFile(readmePath, []byte("unrelated readme\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	t.Chdir(dir)

	readmeBefore := hashTree(t, dir)[readmePath]

	var stdout, stderr bytes.Buffer
	code := run([]string{"init", "--force"}, &stdout, &stderr)

	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr=%q)", code, stderr.String())
	}

	factory, err := os.ReadFile(filepath.Join(dir, "software-factory.yaml")) //nolint:gosec // dir is this test's own t.TempDir() tree, not external input
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if strings.Contains(string(factory), "pre-existing content") {
		t.Errorf("software-factory.yaml was not overwritten: %q", string(factory))
	}

	readmeAfter := hashTree(t, dir)[readmePath]
	if readmeAfter != readmeBefore {
		t.Error("README.md changed, want it untouched")
	}
}

func TestRun_Init_RefusesSymlinkTarget(t *testing.T) {
	dir := t.TempDir()
	initGitRepo(t, dir)
	outside := filepath.Join(t.TempDir(), "elsewhere.yaml")
	if err := os.WriteFile(outside, []byte("elsewhere\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	linkPath := filepath.Join(dir, "software-factory.yaml")
	if err := os.Symlink(outside, linkPath); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	t.Chdir(dir)

	want := "software-factory.yaml is a symlink or a directory, refusing to write through it\n"

	for _, args := range [][]string{{"init"}, {"init", "--force"}} {
		before := hashTree(t, dir)

		var stdout, stderr bytes.Buffer
		code := run(args, &stdout, &stderr)

		if code != 1 {
			t.Fatalf("args=%v: exit code = %d, want 1", args, code)
		}
		if stderr.String() != want {
			t.Errorf("args=%v: stderr = %q, want %q", args, stderr.String(), want)
		}

		target, err := os.Readlink(linkPath)
		if err != nil {
			t.Fatalf("args=%v: Readlink: %v", args, err)
		}
		if target != outside {
			t.Errorf("args=%v: symlink target = %q, want %q", args, target, outside)
		}

		after := hashTree(t, dir)
		if len(before) != len(after) {
			t.Fatalf("args=%v: tree gained or lost files: before=%d after=%d", args, len(before), len(after))
		}
		for path, sum := range before {
			if after[path] != sum {
				t.Errorf("args=%v: %s changed", args, path)
			}
		}
	}
}

// TestRun_Init_ForceRefusesSymlinkToFileInsideRepo is the end-to-end
// counterpart of TestOpenInitTarget_ForceRefusesSymlinkToFileInsideRepo:
// --force must refuse a target that is itself a symlink even when it
// points to another file inside the same repository, not only one
// that escapes it.
func TestRun_Init_ForceRefusesSymlinkToFileInsideRepo(t *testing.T) {
	dir := t.TempDir()
	initGitRepo(t, dir)
	otherPath := filepath.Join(dir, "other.md")
	if err := os.WriteFile(otherPath, []byte("other content\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	linkPath := filepath.Join(dir, "software-factory.yaml")
	if err := os.Symlink("other.md", linkPath); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	t.Chdir(dir)

	before := hashTree(t, dir)

	var stdout, stderr bytes.Buffer
	code := run([]string{"init", "--force"}, &stdout, &stderr)

	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stdout=%q stderr=%q)", code, stdout.String(), stderr.String())
	}
	want := "software-factory.yaml is a symlink or a directory, refusing to write through it\n"
	if stderr.String() != want {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
	}

	other, err := os.ReadFile(otherPath) //nolint:gosec // dir is this test's own t.TempDir() tree
	if err != nil {
		t.Fatalf("ReadFile other.md: %v", err)
	}
	if string(other) != "other content\n" {
		t.Errorf("other.md content = %q, want unchanged", string(other))
	}

	after := hashTree(t, dir)
	if len(before) != len(after) {
		t.Fatalf("tree gained or lost files: before=%d after=%d", len(before), len(after))
	}
	for path, sum := range before {
		if after[path] != sum {
			t.Errorf("%s changed", path)
		}
	}
}

func TestRun_Init_RefusesSymlinkedParentDir(t *testing.T) {
	tests := []struct {
		name      string
		setup     func(t *testing.T, dir, outside string)
		wantBadRel string
	}{
		{
			name: "StagesSymlinked",
			setup: func(t *testing.T, dir, outside string) {
				t.Helper()
				if err := os.Symlink(outside, filepath.Join(dir, "stages")); err != nil {
					t.Fatalf("Symlink: %v", err)
				}
			},
			wantBadRel: "stages",
		},
		{
			name: "AgentsLeadSymlinked",
			setup: func(t *testing.T, dir, outside string) {
				t.Helper()
				if err := os.MkdirAll(filepath.Join(dir, "agents"), 0o750); err != nil {
					t.Fatalf("MkdirAll: %v", err)
				}
				if err := os.Symlink(outside, filepath.Join(dir, "agents", "lead")); err != nil {
					t.Fatalf("Symlink: %v", err)
				}
			},
			wantBadRel: "agents/lead",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			initGitRepo(t, dir)
			outside := t.TempDir()
			tt.setup(t, dir, outside)
			t.Chdir(dir)

			want := tt.wantBadRel + " is a symlink or not a directory, refusing to write through it\n"

			for _, args := range [][]string{{"init"}, {"init", "--force"}} {
				before := hashTree(t, dir)

				var stdout, stderr bytes.Buffer
				code := run(args, &stdout, &stderr)

				if code != 1 {
					t.Fatalf("args=%v: exit code = %d, want 1 (stdout=%q stderr=%q)", args, code, stdout.String(), stderr.String())
				}
				if stderr.String() != want {
					t.Errorf("args=%v: stderr = %q, want %q", args, stderr.String(), want)
				}

				entries, err := os.ReadDir(outside)
				if err != nil {
					t.Fatalf("args=%v: ReadDir outside: %v", args, err)
				}
				if len(entries) != 0 {
					t.Errorf("args=%v: outside dir = %v, want empty", args, entries)
				}

				after := hashTree(t, dir)
				if len(before) != len(after) {
					t.Fatalf("args=%v: tree gained or lost files: before=%d after=%d", args, len(before), len(after))
				}
				for path, sum := range before {
					if after[path] != sum {
						t.Errorf("args=%v: %s changed", args, path)
					}
				}
			}
		})
	}
}

func TestRun_Init_RefusesDirectoryTarget(t *testing.T) {
	dir := t.TempDir()
	initGitRepo(t, dir)
	stageDir := filepath.Join(dir, "stages", "draft.md")
	if err := os.MkdirAll(stageDir, 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	innerFile := filepath.Join(stageDir, "inner.txt")
	if err := os.WriteFile(innerFile, []byte("inner\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	t.Chdir(dir)

	before := hashTree(t, dir)

	var stdout, stderr bytes.Buffer
	code := run([]string{"init", "--force"}, &stdout, &stderr)

	if code != 1 {
		t.Fatalf("exit code = %d, want 1 (stdout=%q)", code, stdout.String())
	}
	want := "stages/draft.md is a symlink or a directory, refusing to write through it\n"
	if stderr.String() != want {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
	}

	after := hashTree(t, dir)
	if len(before) != len(after) {
		t.Fatalf("tree gained or lost files: before=%d after=%d", len(before), len(after))
	}
	for path, sum := range before {
		if after[path] != sum {
			t.Errorf("%s changed", path)
		}
	}
}

// openRootHelper opens dir as an os.Root for a test, closing it on
// cleanup.
func openRootHelper(t *testing.T, dir string) *os.Root {
	t.Helper()
	rt, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatalf("OpenRoot: %v", err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	return rt
}

func TestOpenInitTarget_NoForceRefusesExistingPath(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "software-factory.yaml"), []byte("already here\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	rt := openRootHelper(t, dir)

	f, owned, err := openInitTarget(rt, "software-factory.yaml", false)
	if err == nil {
		_ = f.Close()
		t.Fatal("openInitTarget(force=false) on an existing path succeeded, want an error")
	}
	if !errors.Is(err, fs.ErrExist) {
		t.Errorf("err = %v, want fs.ErrExist", err)
	}
	if owned {
		t.Error("owned = true, want false")
	}

	data, readErr := os.ReadFile(filepath.Join(dir, "software-factory.yaml")) //nolint:gosec // dir is this test's own t.TempDir() tree
	if readErr != nil {
		t.Fatalf("ReadFile: %v", readErr)
	}
	if string(data) != "already here\n" {
		t.Errorf("target content = %q, want unchanged", string(data))
	}
}

func TestOpenInitTarget_NoForceCreatesMissingPath(t *testing.T) {
	dir := t.TempDir()
	rt := openRootHelper(t, dir)

	f, owned, err := openInitTarget(rt, "software-factory.yaml", false)
	if err != nil {
		t.Fatalf("openInitTarget: %v", err)
	}
	if !owned {
		t.Error("owned = false, want true")
	}
	if _, err := f.Write([]byte("content\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(dir, "software-factory.yaml")) //nolint:gosec // dir is this test's own t.TempDir() tree
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(data) != "content\n" {
		t.Errorf("content = %q, want %q", string(data), "content\n")
	}
}

// TestOpenInitTarget_ForceOnMissingPathReportsOwned proves owned is
// true for a --force open as well as a non-force one: ownership
// comes from the exclusive-create attempt every call makes first,
// not from whether --force was given.
func TestOpenInitTarget_ForceOnMissingPathReportsOwned(t *testing.T) {
	dir := t.TempDir()
	rt := openRootHelper(t, dir)

	f, owned, err := openInitTarget(rt, "software-factory.yaml", true)
	if err != nil {
		t.Fatalf("openInitTarget: %v", err)
	}
	defer func() { _ = f.Close() }()
	if !owned {
		t.Error("owned = false, want true")
	}
}

func TestOpenInitTarget_ForceOverwritesRegularFileNotOwned(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "software-factory.yaml"), []byte("old content, longer than the new one\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	rt := openRootHelper(t, dir)

	f, owned, err := openInitTarget(rt, "software-factory.yaml", true)
	if err != nil {
		t.Fatalf("openInitTarget: %v", err)
	}
	if owned {
		t.Error("owned = true, want false: the file already existed, --force only overwrites it")
	}
	if _, err := f.Write([]byte("new\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(dir, "software-factory.yaml")) //nolint:gosec // dir is this test's own t.TempDir() tree
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(data) != "new\n" {
		t.Errorf("content = %q, want %q (truncated, not appended)", string(data), "new\n")
	}
}

func TestOpenInitTarget_ForceRefusesSymlinkToOutsideFile(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "elsewhere.yaml")
	if err := os.WriteFile(outside, []byte("elsewhere\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	target := filepath.Join(dir, "software-factory.yaml")
	if err := os.Symlink(outside, target); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	rt := openRootHelper(t, dir)

	f, owned, err := openInitTarget(rt, "software-factory.yaml", true)
	if err == nil {
		_ = f.Close()
		t.Fatal("openInitTarget(force=true) through a symlink succeeded, want an error")
	}
	if owned {
		t.Error("owned = true, want false")
	}

	data, readErr := os.ReadFile(outside) //nolint:gosec // outside is this test's own t.TempDir() path
	if readErr != nil {
		t.Fatalf("ReadFile outside: %v", readErr)
	}
	if string(data) != "elsewhere\n" {
		t.Errorf("outside content = %q, want unchanged", string(data))
	}
	linkTarget, err := os.Readlink(target)
	if err != nil {
		t.Fatalf("Readlink: %v", err)
	}
	if linkTarget != outside {
		t.Errorf("symlink target = %q, want %q", linkTarget, outside)
	}
}

// TestOpenInitTarget_ForceRefusesSymlinkToFileInsideRepo is the
// regression the os.Root change introduced: os.Root.OpenFile follows
// a symlink whose target resolves inside the repository (it only
// refuses one that would escape), so without openInitTarget's own
// Lstat check, a --force overwrite of a target that is a relative
// in-repo symlink would silently overwrite whatever file it points
// to instead of refusing.
func TestOpenInitTarget_ForceRefusesSymlinkToFileInsideRepo(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "other.md"), []byte("other content\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	target := filepath.Join(dir, "software-factory.yaml")
	if err := os.Symlink("other.md", target); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	rt := openRootHelper(t, dir)

	f, owned, err := openInitTarget(rt, "software-factory.yaml", true)
	if err == nil {
		_ = f.Close()
		t.Fatal("openInitTarget(force=true) through an in-repo symlink succeeded, want an error")
	}
	if owned {
		t.Error("owned = true, want false")
	}

	data, readErr := os.ReadFile(filepath.Join(dir, "other.md")) //nolint:gosec // dir is this test's own t.TempDir() tree
	if readErr != nil {
		t.Fatalf("ReadFile other.md: %v", readErr)
	}
	if string(data) != "other content\n" {
		t.Errorf("other.md content = %q, want unchanged", string(data))
	}
}

// TestWriteItems_RefusesParentSymlinkedBetweenCheckAndWrite drives the
// two write-phase steps directly, the way runInit does: checkWriteTargets
// first (with nothing yet in dir, so it passes), then — simulating a
// concurrent change in the window between check and write — stages is
// replaced with a symlink to an external, empty directory, and only then
// is writeItems called. A parent-directory check that ran once during
// the check phase and was never re-verified at write time would follow
// the swapped-in symlink (via MkdirAll/open on a plain path) and write
// outside the repository; os.Root closes that window structurally, since
// every write-phase path is resolved relative to a root opened once and
// refuses to resolve outside it, however late the symlink appears.
func TestWriteItems_RefusesParentSymlinkedBetweenCheckAndWrite(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()

	items, err := buildWriteItems("your-org", "your-repo", false)
	if err != nil {
		t.Fatalf("buildWriteItems: %v", err)
	}

	if code := checkWriteTargets(dir, items, false, io.Discard); code != 0 {
		t.Fatalf("checkWriteTargets = %d, want 0 (nothing exists yet)", code)
	}

	if err := os.Symlink(outside, filepath.Join(dir, "stages")); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	var stderr bytes.Buffer
	code := writeItems(dir, items, false, &stderr)

	if code != 1 {
		t.Fatalf("writeItems = %d, want 1 (stderr=%q)", code, stderr.String())
	}

	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatalf("ReadDir outside: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("outside dir = %v, want empty", entries)
	}

	if _, err := os.Stat(filepath.Join(dir, "software-factory.yaml")); err == nil {
		t.Error("software-factory.yaml was created despite the symlinked stages parent")
	} else if !os.IsNotExist(err) {
		t.Errorf("stat software-factory.yaml: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "agents")); err == nil {
		t.Error("agents was created despite the symlinked stages parent")
	} else if !os.IsNotExist(err) {
		t.Errorf("stat agents: %v", err)
	}

	target, err := os.Readlink(filepath.Join(dir, "stages"))
	if err != nil {
		t.Fatalf("Readlink: %v", err)
	}
	if target != outside {
		t.Errorf("stages symlink target = %q, want %q", target, outside)
	}
}

// TestWriteItems_ExistingLastTargetBetweenCheckAndWriteRollsBack drives
// the same two steps for the companion race: checkWriteTargets passes
// because nothing exists yet, then — again simulating a concurrent
// change — stages/review.md (the last target in write order) is created
// before writeItems runs. Without --force, O_EXCL correctly refuses to
// overwrite it, but by then writeItems has already created
// software-factory.yaml, agents/lead/agent.md and stages/draft.md; this
// asserts it rolls those back (and the directories it made for them) so
// a refusal changes nothing, matching the "nothing written on refusal"
// guarantee the check phase gives in the ordinary case.
func TestWriteItems_ExistingLastTargetBetweenCheckAndWriteRollsBack(t *testing.T) {
	dir := t.TempDir()

	items, err := buildWriteItems("your-org", "your-repo", false)
	if err != nil {
		t.Fatalf("buildWriteItems: %v", err)
	}

	if code := checkWriteTargets(dir, items, false, io.Discard); code != 0 {
		t.Fatalf("checkWriteTargets = %d, want 0 (nothing exists yet)", code)
	}

	if err := os.MkdirAll(filepath.Join(dir, "stages"), 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stages", "review.md"), []byte("raced in\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	before := hashTree(t, dir)

	var stderr bytes.Buffer
	code := writeItems(dir, items, false, &stderr)

	if code != 1 {
		t.Fatalf("writeItems = %d, want 1 (stderr=%q)", code, stderr.String())
	}
	want := "stages/review.md already exists (use --force to overwrite)\n"
	if stderr.String() != want {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
	}

	after := hashTree(t, dir)
	if len(before) != len(after) {
		t.Fatalf("tree gained or lost files: before=%d after=%d", len(before), len(after))
	}
	for path, sum := range before {
		if after[path] != sum {
			t.Errorf("%s changed", path)
		}
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "stages" {
		t.Errorf("dir entries = %v, want only stages", entries)
	}
}

// TestWriteItems_RollbackNeverDeletesForceOverwrittenPreexistingFile
// proves rollback ownership comes from openInitTarget's own
// exclusive-create result, not a separate pre-open Lstat: with
// --force, software-factory.yaml pre-exists and is overwritten in
// place (not owned), then stages/draft.md fails because stages was
// replaced with a symlink; rollback must remove only what this run
// actually created (agents and agents/lead), and must never delete
// or restore the already-overwritten software-factory.yaml.
func TestWriteItems_RollbackNeverDeletesForceOverwrittenPreexistingFile(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()

	if err := os.WriteFile(filepath.Join(dir, "software-factory.yaml"), []byte("pre-existing content\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "stages")); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	items, err := buildWriteItems("your-org", "your-repo", false)
	if err != nil {
		t.Fatalf("buildWriteItems: %v", err)
	}

	var stderr bytes.Buffer
	code := writeItems(dir, items, true, &stderr)

	if code != 1 {
		t.Fatalf("writeItems = %d, want 1 (stderr=%q)", code, stderr.String())
	}

	factory, err := os.ReadFile(filepath.Join(dir, "software-factory.yaml")) //nolint:gosec // dir is this test's own t.TempDir() tree
	if err != nil {
		t.Fatalf("ReadFile software-factory.yaml: %v", err)
	}
	if strings.Contains(string(factory), "pre-existing content") {
		t.Error("software-factory.yaml was not overwritten before the later failure")
	}

	if _, err := os.Stat(filepath.Join(dir, "agents")); err == nil {
		t.Error("agents was not rolled back after the later failure")
	} else if !os.IsNotExist(err) {
		t.Errorf("stat agents: %v", err)
	}

	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatalf("ReadDir outside: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("outside dir = %v, want empty", entries)
	}
}

// TestRepoFromOrigin_IgnoresHostileGlobalGitConfig proves that the
// isolation isolateGitEnv applies (and initGitRepo applies for every
// other test in this file) actually matters: it writes a global
// gitconfig with a url.<...>.insteadOf rule that rewrites
// git@github.com: to an attacker-controlled host, at the exact path
// ($HOME/.gitconfig) git would read it from absent that isolation,
// then asserts repoFromOrigin still resolves the real GitHub owner
// and name despite it.
func TestRepoFromOrigin_IgnoresHostileGlobalGitConfig(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}

	home := isolateGitEnv(t)
	hostile := "[url \"https://evil.example/\"]\n\tinsteadOf = git@github.com:\n"
	if err := os.WriteFile(filepath.Join(home, ".gitconfig"), []byte(hostile), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	dir := t.TempDir()
	runGit := func(args ...string) {
		cmd := exec.Command("git", args...) //nolint:gosec // test-only: fixed args, dir is t.TempDir()
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-q")
	runGit("remote", "add", "origin", "git@github.com:acme/repo.git")

	owner, name, ok := repoFromOrigin(dir)
	if !ok || owner != "acme" || name != "repo" {
		t.Errorf("repoFromOrigin = (%q, %q, %v), want (\"acme\", \"repo\", true) despite the hostile global gitconfig", owner, name, ok)
	}
}
