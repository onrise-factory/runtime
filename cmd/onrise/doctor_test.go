package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// writeFakeTool writes an always-succeeding fake binary named name
// into dir. git and the agent CLIs print a version string (git's is
// parsed by worktree.VersionAtLeast; the others just need a non-empty
// OK detail); every other tool answers any invocation with exit 0.
func writeFakeTool(t *testing.T, dir, name string) {
	t.Helper()
	body := "exit 0\n"
	switch name {
	case "git":
		body = "echo 'git version 9.9.9'\nexit 0\n"
	case "claude", "codex", "srt", "sbx":
		body = "echo '" + name + " version 1.0.0'\nexit 0\n"
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil { //nolint:gosec // test fixture, not a secret
		t.Fatalf("write fake %s: %v", name, err)
	}
}

// installFakeOnriseTools points PATH at fake binaries for the named
// tools and ONRISE_HOME at a fresh directory, returning it.
func installFakeOnriseTools(t *testing.T, names ...string) (home string) {
	t.Helper()
	t.Setenv("GITHUB_TOKEN", "x")
	home = t.TempDir()
	t.Setenv("ONRISE_HOME", home)

	dir := t.TempDir()
	for _, name := range names {
		writeFakeTool(t, dir, name)
	}
	t.Setenv("PATH", dir)
	return home
}

var allTools = []string{"git", "gh", "claude", "codex", "srt", "sbx", "node", "bwrap"}

var checkLineRe = regexp.MustCompile(`^(OK|WARN|FAIL) \S+: .+$`)

type jsonReport struct {
	Checks []struct {
		Name   string `json:"name"`
		Level  string `json:"level"`
		Detail string `json:"detail"`
	} `json:"checks"`
	Exit int `json:"exit"`
}

func runDoctorBoth(t *testing.T, extraArgs ...string) (textOut string, report jsonReport, textCode, jsonCode int) {
	t.Helper()
	var text, textErr bytes.Buffer
	textCode = run(append([]string{"doctor"}, extraArgs...), &text, &textErr)
	if textErr.String() != "" {
		t.Errorf("stderr = %q, want empty", textErr.String())
	}

	var js, jsErr bytes.Buffer
	jsonCode = run(append([]string{"doctor", "--json"}, extraArgs...), &js, &jsErr)
	if err := json.Unmarshal(js.Bytes(), &report); err != nil {
		t.Fatalf("Unmarshal: %v, got %s", err, js.String())
	}
	return text.String(), report, textCode, jsonCode
}

// TestRun_Doctor_TextAndJSONAgree proves AC1 (one line per check, in
// the fixed order, matching <LEVEL> <name>: <detail>) and AC2 (--json
// carries the same name/level/detail triples, and the same exit code).
func TestRun_Doctor_TextAndJSONAgree(t *testing.T) {
	installFakeOnriseTools(t, allTools...)

	textOut, report, textCode, jsonCode := runDoctorBoth(t)

	if textCode != 0 || jsonCode != 0 {
		t.Errorf("text exit = %d, json exit = %d, want both 0", textCode, jsonCode)
	}
	if textCode != jsonCode {
		t.Errorf("text exit = %d, json exit = %d, want equal", textCode, jsonCode)
	}

	lines := strings.Split(strings.TrimRight(textOut, "\n"), "\n")
	wantNames := []string{"git", "github", "claude", "codex", "srt", "sbx", "onrise_home", "server"}
	if len(lines) != len(wantNames) || len(lines) != len(report.Checks) {
		t.Fatalf("got %d text lines, %d json checks, want %d:\n%s", len(lines), len(report.Checks), len(wantNames), textOut)
	}
	for i, line := range lines {
		if !checkLineRe.MatchString(line) {
			t.Errorf("line %q does not match <LEVEL> <name>: <detail>", line)
		}
		if !strings.Contains(line, " "+wantNames[i]+":") {
			t.Errorf("line %d = %q, want it to name check %q in order", i, line, wantNames[i])
		}
		c := report.Checks[i]
		if want := c.Level + " " + c.Name + ": " + c.Detail; line != want {
			t.Errorf("line %d = %q, want %q (from JSON)", i, line, want)
		}
	}
}

// TestRun_Doctor_MultiLineVersionOutputStaysOneLine proves that git,
// claude and srt each still produce exactly one report line, in both
// output modes, when their --version prints extra lines (here, a
// second line holding a token-like value), with that token never
// surfacing in either.
func TestRun_Doctor_MultiLineVersionOutputStaysOneLine(t *testing.T) {
	const secondLineToken = "sekrit-token-abc123" //nolint:gosec // test fixture: a token-like value that must never leak, not a real credential
	t.Setenv("GITHUB_TOKEN", "x")
	t.Setenv("ONRISE_HOME", t.TempDir())

	dir := t.TempDir()
	for _, name := range allTools {
		writeFakeTool(t, dir, name)
	}
	for _, name := range []string{"git", "claude", "srt"} {
		script := "#!/bin/sh\nprintf '" + name + " version 9.9.9\\n" + secondLineToken + "\\n'\nexit 0\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700); err != nil { //nolint:gosec // test fixture, not a secret
			t.Fatalf("write fake %s: %v", name, err)
		}
	}
	t.Setenv("PATH", dir)

	textOut, report, textCode, jsonCode := runDoctorBoth(t)

	if textCode != 0 || jsonCode != 0 {
		t.Fatalf("text exit = %d, json exit = %d, want both 0 (out: %s)", textCode, jsonCode, textOut)
	}
	lines := strings.Split(strings.TrimRight(textOut, "\n"), "\n")
	if len(lines) != len(report.Checks) {
		t.Fatalf("got %d text lines, want one per check (%d)", len(lines), len(report.Checks))
	}
	if strings.Contains(textOut, secondLineToken) {
		t.Errorf("text output contains the second line's token: %q", textOut)
	}
	for _, c := range report.Checks {
		if strings.Contains(c.Detail, secondLineToken) {
			t.Errorf("json check %+v detail contains the second line's token", c)
		}
	}
}

func TestRun_Doctor_UnknownFlagExitsTwo(t *testing.T) {
	var stdout, stderr bytes.Buffer

	code := run([]string{"doctor", "--bogus"}, &stdout, &stderr)

	if code != 2 {
		t.Errorf("exit code = %d, want 2", code)
	}
	if stdout.String() != "" {
		t.Errorf("stdout = %q, want empty", stdout.String())
	}
	if stderr.String() != usage {
		t.Errorf("stderr = %q, want usage message", stderr.String())
	}
}

func TestRun_Doctor_JSONExitCodeMatchesReport(t *testing.T) {
	tests := []struct {
		name         string
		tools        []string
		wantExitCode int
	}{
		{"every required tool OK", allTools, 0},
		{"no claude and no codex on PATH", []string{"git", "gh"}, 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			installFakeOnriseTools(t, tt.tools...)

			_, report, textCode, jsonCode := runDoctorBoth(t)

			if textCode != tt.wantExitCode {
				t.Errorf("text exit code = %d, want %d", textCode, tt.wantExitCode)
			}
			if jsonCode != tt.wantExitCode {
				t.Errorf("json exit code = %d, want %d", jsonCode, tt.wantExitCode)
			}
			if report.Exit != tt.wantExitCode {
				t.Errorf("json report.Exit = %d, want %d", report.Exit, tt.wantExitCode)
			}
		})
	}
}

func TestRun_Doctor_EveryNonOKLineHasAHint(t *testing.T) {
	t.Setenv("GITHUB_TOKEN", "")
	t.Setenv("GH_TOKEN", "")

	parent := t.TempDir()
	home := filepath.Join(parent, "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatalf("Mkdir home: %v", err)
	}
	if err := os.Chmod(parent, 0o000); err != nil { //nolint:gosec // test fixture: deliberately unreadable, exercises the stat-error FAIL path
		t.Fatalf("Chmod parent: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) }) //nolint:gosec // test cleanup: restores access so t.TempDir() can remove it
	t.Setenv("ONRISE_HOME", home)

	dir := t.TempDir()
	writeFakeTool(t, dir, "sbx")
	t.Setenv("PATH", dir)

	hints := []string{"install", "run", "chmod", "set", "remove"}
	hasHint := func(s string) bool {
		for _, h := range hints {
			if strings.Contains(s, h) {
				return true
			}
		}
		return false
	}

	textOut, report, _, _ := runDoctorBoth(t)

	textLines := strings.Split(strings.TrimRight(textOut, "\n"), "\n")
	if len(textLines) != len(report.Checks) {
		t.Fatalf("text has %d lines, json has %d checks", len(textLines), len(report.Checks))
	}
	for i, c := range report.Checks {
		if c.Level == "OK" {
			continue
		}
		if !hasHint(c.Detail) {
			t.Errorf("non-OK json check %+v has no recognizable fix hint", c)
		}
		if want := c.Level + " " + c.Name + ": " + c.Detail; textLines[i] != want {
			t.Errorf("text line %q != json-derived %q", textLines[i], want)
		}
	}
}
