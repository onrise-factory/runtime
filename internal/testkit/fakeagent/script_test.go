package fakeagent

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "script.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func outputLines(t *testing.T, out *bytes.Buffer) []map[string]any {
	t.Helper()
	var lines []map[string]any
	sc := bufio.NewScanner(out)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("output line %q is not JSON: %v", sc.Text(), err)
		}
		lines = append(lines, m)
	}
	return lines
}

func TestScript_EditJSONLExit(t *testing.T) {
	dir := t.TempDir()
	script := writeScript(t, `{"steps": [
		{"kind": "edit", "path": "sub/hello.txt", "content": "hi\n"},
		{"kind": "jsonl", "line": {"type": "assistant", "n": 1}},
		{"kind": "exit", "code": 3},
		{"kind": "edit", "path": "never.txt", "content": "x"}
	]}`)
	var stdout, stderr bytes.Buffer
	if code := RunScript(script, dir, &stdout, &stderr); code != 3 {
		t.Fatalf("exit code = %d, want 3 (stderr: %s)", code, stderr.String())
	}
	got, err := os.ReadFile(filepath.Join(dir, "sub", "hello.txt")) //nolint:gosec // test-only: a path under this test's temp directory
	if err != nil || string(got) != "hi\n" {
		t.Errorf("edited file = %q, %v; want %q", got, err, "hi\n")
	}
	if _, err := os.Stat(filepath.Join(dir, "never.txt")); !os.IsNotExist(err) {
		t.Errorf("a step after exit ran: stat err = %v", err)
	}
	if want := "{\"type\":\"assistant\",\"n\":1}\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
}

func TestScript_ReadRecordsSuccessAndFailure(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "present.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	absent := filepath.Join(t.TempDir(), "absent.txt")
	script := writeScript(t, `{"steps": [
		{"kind": "read", "path": "present.txt"},
		{"kind": "read", "path": `+jsonString(absent)+`}
	]}`)
	var stdout, stderr bytes.Buffer
	if code := RunScript(script, dir, &stdout, &stderr); code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr: %s)", code, stderr.String())
	}
	lines := outputLines(t, &stdout)
	if len(lines) != 2 {
		t.Fatalf("output = %v, want 2 read lines", lines)
	}
	if lines[0]["path"] != "present.txt" || lines[0]["ok"] != true {
		t.Errorf("read of existing path = %v, want ok=true", lines[0])
	}
	if lines[1]["path"] != absent || lines[1]["ok"] != false || lines[1]["error"] == "" {
		t.Errorf("read of missing path = %v, want ok=false with an error", lines[1])
	}
}

func TestScript_SpawnAndSleep(t *testing.T) {
	script := writeScript(t, `{"steps": [
		{"kind": "spawn", "args": ["sh", "-c", "exit 4"], "wait": true},
		{"kind": "sleep", "duration": "1ms"}
	]}`)
	var stdout, stderr bytes.Buffer
	if code := RunScript(script, t.TempDir(), &stdout, &stderr); code != 0 {
		t.Fatalf("exit code = %d, want 0 (stderr: %s)", code, stderr.String())
	}
	lines := outputLines(t, &stdout)
	if len(lines) != 1 || lines[0]["type"] != "fakeagent_spawn" || lines[0]["code"] != float64(4) || lines[0]["pid"] == float64(0) {
		t.Errorf("spawn output = %v, want one fakeagent_spawn line with code 4 and a pid", lines)
	}
}

func TestScript_MissingOrMalformedExitsTwoNamingPath(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		"trailing data": writeScript(t, `{"steps": [{"kind": "exit", "code": 3}]} garbage`),
		"edit via link": writeScript(t, `{"steps": [{"kind": "edit", "path": "link/escaped.txt", "content": "x"}]}`),
		"missing":       filepath.Join(t.TempDir(), "nope.json"),
		"not JSON":      writeScript(t, `{"steps": [`),
		"unknown kind":  writeScript(t, `{"steps": [{"kind": "dance"}]}`),
		"edit escapes":  writeScript(t, `{"steps": [{"kind": "edit", "path": "../out.txt"}]}`),
		"bad duration":  writeScript(t, `{"steps": [{"kind": "sleep", "duration": "soon"}]}`),
		"bad line":      writeScript(t, `{"steps": [{"kind": "jsonl"}]}`),
	}
	for name, path := range cases {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := RunScript(path, dir, &stdout, &stderr); code != 2 {
				t.Errorf("exit code = %d, want 2", code)
			}
			if !strings.Contains(stderr.String(), path) {
				t.Errorf("stderr = %q, want it to name %s", stderr.String(), path)
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout = %q, want nothing run", stdout.String())
			}
		})
	}
	if _, err := os.Stat(filepath.Join(outside, "escaped.txt")); !os.IsNotExist(err) {
		t.Errorf("edit through a symlink wrote outside the working directory (stat err = %v)", err)
	}
}

func TestScript_StepsAfterExitNeverRun(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	script := writeScript(t, `{"steps": [{"kind": "exit", "code": 3}, {"kind": "edit", "path": "link/escaped.txt", "content": "x"}]}`)
	var stdout, stderr bytes.Buffer
	if code := RunScript(script, dir, &stdout, &stderr); code != 3 {
		t.Errorf("exit code = %d, want 3 from the exit step (stderr: %s)", code, stderr.String())
	}
	if _, err := os.Stat(filepath.Join(outside, "escaped.txt")); !os.IsNotExist(err) {
		t.Errorf("an edit after exit wrote outside the working directory (stat err = %v)", err)
	}
}

func TestRun_ScriptFromFlagOrEnvironment(t *testing.T) {
	script := writeScript(t, `{"steps": [{"kind": "jsonl", "line": {"ok": true}}, {"kind": "exit", "code": 5}]}`)

	var stdout bytes.Buffer
	if code := Run([]string{"-script=" + script}, &stdout); code != 5 || stdout.String() != "{\"ok\":true}\n" {
		t.Errorf("-script: code = %d, stdout = %q", code, stdout.String())
	}

	t.Setenv(ScriptEnv, script)
	stdout.Reset()
	// Arguments a real CLI would get are ignored when the script comes from the environment.
	if code := Run([]string{"-p", "do the task", "--output-format", "stream-json"}, &stdout); code != 5 || stdout.String() != "{\"ok\":true}\n" {
		t.Errorf("%s: code = %d, stdout = %q", ScriptEnv, code, stdout.String())
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
