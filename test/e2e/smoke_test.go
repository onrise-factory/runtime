//go:build unix

package e2e

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/onrise-factory/runtime/internal/testkit/fakeagent"
	"github.com/onrise-factory/runtime/internal/transcript"
)

// TestSmoke proves the environment works end to end with what the onrise
// binary supports today: run onrise, run the scripted claude from PATH,
// read its transcript, and push its edit to the file:// remote.
func TestSmoke(t *testing.T) {
	e := New(t)

	v := e.Onrise("--version")
	if v.Code != 0 || !strings.HasPrefix(v.Stdout, "onrise ") {
		t.Fatalf("onrise --version = %d %q %q, want exit 0 and a version line", v.Code, v.Stdout, v.Stderr)
	}

	script := e.WriteScript(fakeagent.Script{Steps: []fakeagent.Step{
		{Kind: fakeagent.StepEdit, Path: "hello.txt", Content: "hello from the fake agent\n"},
		{Kind: fakeagent.StepJSONL, Line: json.RawMessage(`{"type":"system","subtype":"init","session_id":"smoke"}`)},
		{Kind: fakeagent.StepJSONL, Line: json.RawMessage(`{"type":"result","subtype":"success","is_error":false}`)},
		{Kind: fakeagent.StepExit, Code: 0},
	}})
	res := e.Claude(script, "-p", "say hello", "--output-format", "stream-json")
	if res.Code != 0 {
		t.Fatalf("claude exit = %d, stderr: %s", res.Code, res.Stderr)
	}

	var types []string
	r := transcript.NewReader(strings.NewReader(res.Stdout), transcript.Options{})
	for line, err := r.Next(); !errors.Is(err, io.EOF); line, err = r.Next() {
		var msg struct{ Type string }
		if err != nil || json.Unmarshal(line.Data, &msg) != nil {
			t.Fatalf("transcript line %d: %v", line.Number, err)
		}
		types = append(types, msg.Type)
	}
	if strings.Join(types, ",") != "system,result" {
		t.Errorf("transcript types = %v, want [system result]", types)
	}

	if data, err := os.ReadFile(filepath.Join(e.WorkDir, "hello.txt")); err != nil || string(data) != "hello from the fake agent\n" {
		t.Fatalf("agent edit = %q, %v", data, err)
	}
	e.Git(e.WorkDir, "add", "hello.txt")
	e.Git(e.WorkDir, "commit", "--quiet", "-m", "agent edit")
	e.Git(e.WorkDir, "push", "--quiet", "origin", "HEAD:main")
	if got := e.Git(e.Root, "--git-dir="+e.RepoDir, "log", "-1", "--format=%s", "main"); got != "agent edit" {
		t.Errorf("remote main head = %q, want the pushed agent edit", got)
	}

	resp, err := http.Get(e.GitHub.URL + "/repos/acme/app/issues/comments") //nolint:gosec // test-only: the fake GitHub server on loopback
	if err != nil || resp.Body.Close() != nil || resp.StatusCode != http.StatusOK {
		t.Errorf("fake GitHub did not answer: %v", err)
	}
}
