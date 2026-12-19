package fakegithub

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"path/filepath"
	"testing"

	"github.com/onrise-factory/runtime/internal/testkit/fakegithub/ghlog"
)

func listen(t *testing.T) *Server {
	t.Helper()
	s, err := Listen("127.0.0.1:0", filepath.Join(t.TempDir(), "gh.log.jsonl"))
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func postIssueComment(t *testing.T, s *Server, repo, issue, id, body string) {
	t.Helper()
	b, _ := json.Marshal(commentPayload{ID: id, Body: body})
	resp, err := http.Post(s.URL+"/repos/"+repo+"/issues/"+issue+"/comments", "application/json", bytes.NewReader(b)) //nolint:gosec // test-only: s.URL is the loopback server this test started
	if err != nil {
		t.Fatalf("POST comment: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("POST comment status = %d, want 200", resp.StatusCode)
	}
}

func searchMarker(t *testing.T, s *Server, repo, marker string) []ghlog.CommentRecord {
	t.Helper()
	resp, err := http.Get(s.URL + "/repos/" + repo + "/issues/comments?marker=" + url.QueryEscape(marker)) //nolint:gosec // test-only: s.URL is the loopback server this test started
	if err != nil {
		t.Fatalf("GET comments: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out []ghlog.CommentRecord
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("Decode: %v", err)
	}
	return out
}

func TestMarkerSearch_ReturnsExactlyTheMatchingComments(t *testing.T) {
	s := listen(t)
	const m1 = "<!-- onrise:run-1/plan -->"
	postIssueComment(t, s, "acme/app", "7", "c1", "Plan ready "+m1)
	postIssueComment(t, s, "acme/app", "7", "c2", "no marker here")
	postIssueComment(t, s, "acme/app", "8", "c3", "again "+m1)
	postIssueComment(t, s, "acme/app", "7", "c4", "other <!-- onrise:run-1/plan-2 -->")
	postIssueComment(t, s, "acme/other", "7", "c5", "different repo "+m1)

	got := searchMarker(t, s, "acme/app", m1)
	if len(got) != 2 || got[0].ID != "c1" || got[1].ID != "c3" {
		t.Errorf("marker search = %+v, want c1 and c3 only", got)
	}
	if got[0].Repo != "acme/app" || got[0].Issue != "7" {
		t.Errorf("first match = %+v, want repo acme/app issue 7", got[0])
	}
	if got := searchMarker(t, s, "acme/app", "<!-- onrise:unknown -->"); len(got) != 0 {
		t.Errorf("unknown marker = %+v, want none", got)
	}
	if got := searchMarker(t, s, "acme/app", ""); len(got) != 0 {
		t.Errorf("empty marker = %+v, want none", got)
	}
}

func TestListen_RefusesNonLoopbackAndStopsOnClose(t *testing.T) {
	if _, err := Listen("0.0.0.0:0", filepath.Join(t.TempDir(), "gh.log.jsonl")); err == nil {
		t.Fatal("Listen on 0.0.0.0 succeeded, want a refusal")
	}
	s, err := Listen("127.0.0.1:0", filepath.Join(t.TempDir(), "gh.log.jsonl"))
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if resp, err := http.Get(s.URL + "/comments"); err == nil { //nolint:gosec // test-only: s.URL is the loopback server this test started
		_ = resp.Body.Close()
		t.Error("server still answers after Close")
	}
}
