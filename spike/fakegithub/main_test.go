package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func buildFakeGitHub(t *testing.T) string {
	t.Helper()
	binPath := filepath.Join(t.TempDir(), "fakegithub")
	cmd := exec.Command("go", "build", "-o", binPath, ".") //nolint:gosec // test-only: fixed args plus a t.TempDir() path, no attacker-controlled input
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fakegithub: %v\n%s", err, out)
	}
	return binPath
}

// freeAddr reserves a loopback port by briefly listening on it, then closes
// the listener so the fake GitHub binary can bind it instead.
func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatalf("Close listener: %v", err)
	}
	return addr
}

func waitUntilUp(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(fmt.Sprintf("http://%s/comments", addr)) //nolint:gosec // test-only: addr is a loopback address this test reserved itself
		if err == nil {
			_ = resp.Body.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("server at %s never came up", addr)
}

func startFakeGitHub(t *testing.T, binPath, addr, logPath string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(binPath, "-addr="+addr, "-log="+logPath) //nolint:gosec // test-only: binPath is the binary this test just built
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	waitUntilUp(t, addr)
	return cmd
}

func postJSON(t *testing.T, addr, path string, body any) *http.Response {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	resp, err := http.Post(fmt.Sprintf("http://%s%s", addr, path), "application/json", bytes.NewReader(b)) //nolint:gosec // test-only: addr is a loopback address this test reserved itself
	if err != nil {
		t.Fatalf("Post(%s): %v", path, err)
	}
	return resp
}

func getComments(t *testing.T, addr string) []commentPayload {
	t.Helper()
	resp, err := http.Get(fmt.Sprintf("http://%s/comments", addr)) //nolint:gosec // test-only: addr is a loopback address this test reserved itself
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var comments []commentPayload
	if err := json.NewDecoder(resp.Body).Decode(&comments); err != nil {
		t.Fatalf("Decode: %v", err)
	}
	return comments
}

func TestFakeGitHub_PostCommentThenGet_ReturnsIt(t *testing.T) {
	binPath := buildFakeGitHub(t)
	addr := freeAddr(t)
	logPath := filepath.Join(t.TempDir(), "gh.log.jsonl")

	cmd := startFakeGitHub(t, binPath, addr, logPath)
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()

	resp := postJSON(t, addr, "/comments", commentPayload{ID: "c1", Body: "hello"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /comments status = %d, want 200", resp.StatusCode)
	}
	_ = resp.Body.Close()

	comments := getComments(t, addr)
	if len(comments) != 1 || comments[0].ID != "c1" || comments[0].Body != "hello" {
		t.Errorf("comments = %+v, want [{c1 hello}]", comments)
	}
}

func TestFakeGitHub_DuplicateMarker_Returns409(t *testing.T) {
	binPath := buildFakeGitHub(t)
	addr := freeAddr(t)
	logPath := filepath.Join(t.TempDir(), "gh.log.jsonl")

	cmd := startFakeGitHub(t, binPath, addr, logPath)
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()

	first := postJSON(t, addr, "/comments", commentPayload{ID: "c1", Body: "hello", Marker: "m1"})
	if first.StatusCode != http.StatusOK {
		t.Fatalf("first POST status = %d, want 200", first.StatusCode)
	}
	_ = first.Body.Close()

	second := postJSON(t, addr, "/comments", commentPayload{ID: "c2", Body: "hello again", Marker: "m1"})
	if second.StatusCode != http.StatusConflict {
		t.Fatalf("second POST status = %d, want 409", second.StatusCode)
	}
	_ = second.Body.Close()

	comments := getComments(t, addr)
	if len(comments) != 1 {
		t.Errorf("comments = %+v, want exactly 1 (duplicate marker rejected)", comments)
	}
}

func TestFakeGitHub_PersistsAcrossRestart(t *testing.T) {
	binPath := buildFakeGitHub(t)
	logPath := filepath.Join(t.TempDir(), "gh.log.jsonl")

	addr1 := freeAddr(t)
	cmd1 := startFakeGitHub(t, binPath, addr1, logPath)

	resp := postJSON(t, addr1, "/comments", commentPayload{ID: "c1", Body: "before restart"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST status = %d, want 200", resp.StatusCode)
	}
	_ = resp.Body.Close()

	if err := cmd1.Process.Kill(); err != nil {
		t.Fatalf("Kill: %v", err)
	}
	_ = cmd1.Wait()

	addr2 := freeAddr(t)
	cmd2 := startFakeGitHub(t, binPath, addr2, logPath)
	defer func() { _ = cmd2.Process.Kill(); _ = cmd2.Wait() }()

	comments := getComments(t, addr2)
	if len(comments) != 1 || comments[0].ID != "c1" || comments[0].Body != "before restart" {
		t.Errorf("comments after restart = %+v, want the comment posted before the kill", comments)
	}
}
