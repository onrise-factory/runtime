package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/github"
	"github.com/onrise-factory/runtime/internal/testkit/fakegithub"
)

// harnessGitHubUserID/Login are the fixed author every translated comment
// is attributed to: the fake server has no authenticated-user concept, so
// github.Client's own author check needs something fixed to compare
// against.
const (
	harnessGitHubUserID    = int64(1)
	harnessGitHubUserLogin = "onrise-harness"
)

// harnessCommentSeq assigns commentWire's required int64 ID to a fake
// comment, which carries only a string ID (or none, for a freshly posted
// one).
var harnessCommentSeq atomic.Int64

// githubTranslatingTransport bridges github.Client's real request shapes
// to the fake GitHub server's own (design.md: different paths and
// response shapes). Anything not matched below passes through unchanged.
type githubTranslatingTransport struct{ base string }

func (t *githubTranslatingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Path == "/user" && req.Method == http.MethodGet {
		return jsonResponse(req, ghUserWire{ID: harnessGitHubUserID, Login: harnessGitHubUserLogin})
	}
	if owner, repo, number, ok := parseIssueCommentsPath(req.URL.Path); ok {
		if req.Method == http.MethodGet {
			return t.listIssueComments(req, owner, repo, number)
		}
		if req.Method == http.MethodPost {
			return t.postIssueComment(req, owner, repo, number)
		}
	}
	if _, _, ok := parsePullsPath(req.URL.Path); ok {
		if req.Method == http.MethodGet {
			return t.listPulls(req)
		}
		if req.Method == http.MethodPost {
			return t.createPull(req)
		}
	}
	return http.DefaultTransport.RoundTrip(req)
}

// parseIssueCommentsPath matches "/repos/{owner}/{repo}/issues/{number}/comments".
func parseIssueCommentsPath(path string) (owner, repo string, number int, ok bool) {
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(parts) != 6 || parts[0] != "repos" || parts[3] != "issues" || parts[5] != "comments" {
		return "", "", 0, false
	}
	n, err := strconv.Atoi(parts[4])
	if err != nil {
		return "", "", 0, false
	}
	return parts[1], parts[2], n, true
}

// parsePullsPath matches "/repos/{owner}/{repo}/pulls".
func parsePullsPath(path string) (owner, repo string, ok bool) {
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(parts) != 4 || parts[0] != "repos" || parts[3] != "pulls" {
		return "", "", false
	}
	return parts[1], parts[2], true
}

type ghUserWire struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
}

type commentWireOut struct {
	ID   int64      `json:"id"`
	Body string     `json:"body"`
	User ghUserWire `json:"user"`
}

type prWireOut struct {
	Number  int    `json:"number"`
	HTMLURL string `json:"html_url"`
	State   string `json:"state"`
	Draft   bool   `json:"draft"`
	Head    struct {
		Ref string `json:"ref"`
	} `json:"head"`
}

// fakeCommentRecord/fakePullRecord mirror ghlog's own unexported record
// shapes by JSON field name, the public contract this transport reads and
// writes.
type fakeCommentRecord struct {
	ID    string `json:"id"`
	Body  string `json:"body"`
	Issue string `json:"issue,omitempty"`
}

type fakePullRecord struct {
	ID     string `json:"id"`
	Branch string `json:"branch,omitempty"`
}

// listIssueComments answers FindCommentByMarker's GET from the fake
// server's one bulk endpoint, filtered to number and reshaped into
// commentWire, every comment attributed to the harness's fixed user so
// the author check passes.
func (t *githubTranslatingTransport) listIssueComments(req *http.Request, owner, repo string, number int) (*http.Response, error) {
	var records []fakeCommentRecord
	if err := t.fakeGet(req.Context(), "/repos/"+owner+"/"+repo+"/issues/comments", &records); err != nil {
		return nil, err
	}
	issue := strconv.Itoa(number)
	out := make([]commentWireOut, 0, len(records))
	for _, r := range records {
		if r.Issue != issue {
			continue
		}
		out = append(out, commentWireOut{ID: parseOrAssignID(r.ID), Body: r.Body, User: ghUserWire{ID: harnessGitHubUserID, Login: harnessGitHubUserLogin}})
	}
	return jsonResponse(req, out)
}

// postIssueComment passes the body straight through to the fake server's
// own issue-scoped endpoint, then reshapes the response (whose ID is a
// string) into commentWire (int64).
func (t *githubTranslatingTransport) postIssueComment(req *http.Request, owner, repo string, number int) (*http.Response, error) {
	var body struct {
		Body string `json:"body"`
	}
	if err := decodeRequestBody(req, &body); err != nil {
		return nil, err
	}
	var rec fakeCommentRecord
	if err := t.fakePost(req.Context(), "/repos/"+owner+"/"+repo+"/issues/"+strconv.Itoa(number)+"/comments", map[string]string{"body": body.Body}, &rec); err != nil {
		return nil, err
	}
	return jsonResponse(req, commentWireOut{ID: harnessCommentSeq.Add(1), Body: rec.Body, User: ghUserWire{ID: harnessGitHubUserID, Login: harnessGitHubUserLogin}})
}

// listPulls answers findOpenPR's GET from the fake server's bulk /pulls,
// filtered by head branch (the fake has no PR-state concept: every stored
// pull request is treated as open).
func (t *githubTranslatingTransport) listPulls(req *http.Request) (*http.Response, error) {
	_, branch, _ := strings.Cut(req.URL.Query().Get("head"), ":")
	var records []fakePullRecord
	if err := t.fakeGet(req.Context(), "/pulls", &records); err != nil {
		return nil, err
	}
	out := make([]prWireOut, 0, 1)
	for _, r := range records {
		if r.Branch != branch {
			continue
		}
		w := prWireOut{Number: 1, HTMLURL: "https://harness.invalid/pulls/" + r.ID, State: "open", Draft: true}
		w.Head.Ref = r.Branch
		out = append(out, w)
	}
	return jsonResponse(req, out)
}

// createPull translates OpenDraftPR's POST (head/base/draft) into the
// fake server's own shape (id/branch), then reshapes its response back.
func (t *githubTranslatingTransport) createPull(req *http.Request) (*http.Response, error) {
	var body struct {
		Title string `json:"title"`
		Body  string `json:"body"`
		Head  string `json:"head"`
		Draft bool   `json:"draft"`
	}
	if err := decodeRequestBody(req, &body); err != nil {
		return nil, err
	}
	var rec fakePullRecord
	if err := t.fakePost(req.Context(), "/pulls", map[string]any{"id": "pr-" + body.Head, "title": body.Title, "body": body.Body, "branch": body.Head}, &rec); err != nil {
		return nil, err
	}
	w := prWireOut{Number: 1, HTMLURL: "https://harness.invalid/pulls/" + rec.ID, State: "open", Draft: body.Draft}
	w.Head.Ref = rec.Branch
	return jsonResponse(req, w)
}

// parseOrAssignID turns a fake record's string ID into the int64 the wire
// format requires; a seeded fixture's ID is never read back by identity.
func parseOrAssignID(id string) int64 {
	if n, err := strconv.ParseInt(id, 10, 64); err == nil {
		return n
	}
	return harnessCommentSeq.Add(1)
}

func decodeRequestBody(req *http.Request, out any) error {
	if req.Body == nil {
		return nil
	}
	defer func() { _ = req.Body.Close() }()
	return json.NewDecoder(req.Body).Decode(out)
}

func jsonResponse(req *http.Request, v any) (*http.Response, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Status:     http.StatusText(http.StatusOK),
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(b)),
		Request:    req,
	}, nil
}

func (t *githubTranslatingTransport) fakeGet(ctx context.Context, path string, out any) error {
	return fakeGitHubDo(ctx, http.MethodGet, t.base+path, nil, out)
}

func (t *githubTranslatingTransport) fakePost(ctx context.Context, path string, body, out any) error {
	return fakeGitHubDo(ctx, http.MethodPost, t.base+path, body, out)
}

// fakeGitHubDo sends one request directly to the fake GitHub server
// (never back through a translating transport) and decodes its JSON
// response into out; used both by the translation layer's own backend
// calls and by test fixtures that seed or count the fake server's state.
func fakeGitHubDo(ctx context.Context, method, url string, body, out any) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reader) //nolint:gosec // url is built from a harness-controlled fake GitHub address and literal paths, never external input
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s %s: status %d", method, url, resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// newHarnessGitHubClient returns a real *github.Client talking to the
// fake GitHub server at fakeAddr through githubTranslatingTransport, so
// every recognition path runs production code, not a reimplementation.
func newHarnessGitHubClient(ctx context.Context, fakeAddr string) (*github.Client, error) {
	return github.New(ctx,
		github.WithBaseURL(fakeAddr),
		github.WithToken("harness-token"),
		github.WithHTTPClient(&http.Client{Transport: &githubTranslatingTransport{base: fakeAddr}}),
		// The production client throttles to one request/second; skip it
		// here so a 50-iteration manual run isn't dominated by sleeping.
		github.WithClock(time.Now, func(context.Context, time.Duration) error { return nil }),
	)
}

// harnessGitHub adapts a real *github.Client plus a local bare repository
// to pipeline.GitHub. Push has no REST counterpart to translate, so it
// pushes to a local bare repository this harness owns instead.
type harnessGitHub struct {
	client      *github.Client
	owner, repo string
	issueNumber int
}

func (g *harnessGitHub) Push(ctx context.Context, dir, branch, expected string) error {
	_, err := git(ctx, dir, "push", "--force-with-lease=refs/heads/"+branch+":"+expected, "origin", branch+":"+branch)
	return err
}

func (g *harnessGitHub) OpenDraftPR(ctx context.Context, _, _, head, base, title, body string) (github.PullRequest, error) {
	return g.client.OpenDraftPR(ctx, g.owner, g.repo, head, base, title, body)
}

func (g *harnessGitHub) PostComment(ctx context.Context, _, _ string, _ int, run, step, attempt, body string) (github.Comment, bool, error) {
	return g.client.PostComment(ctx, g.owner, g.repo, g.issueNumber, run, step, attempt, body)
}

// seedFakeComment and seedFakePR establish "GitHub already has this"
// directly against the fake server, bypassing github.Client entirely, so
// a test can set up recognition fixtures before exercising it.
func seedFakeComment(ctx context.Context, fakeAddr, owner, repo string, number int, marker, body string) error {
	return fakeGitHubDo(ctx, http.MethodPost, fakeAddr+"/repos/"+owner+"/"+repo+"/issues/"+strconv.Itoa(number)+"/comments", map[string]string{"body": marker + "\n" + body}, nil)
}

func seedFakePR(ctx context.Context, fakeAddr, branch string) error {
	return fakeGitHubDo(ctx, http.MethodPost, fakeAddr+"/pulls", map[string]string{"id": "seed-" + branch, "branch": branch}, nil)
}

// fakeCreationCounts returns the fake server's total, unfiltered comment
// and pull-request counts, read through its own bulk endpoints, so a test
// comparing before/after replay is comparing the real creation log.
func fakeCreationCounts(ctx context.Context, fakeAddr string) (comments, pulls int, err error) {
	var c, p []json.RawMessage
	if err := fakeGitHubDo(ctx, http.MethodGet, fakeAddr+"/comments", nil, &c); err != nil {
		return 0, 0, err
	}
	if err := fakeGitHubDo(ctx, http.MethodGet, fakeAddr+"/pulls", nil, &p); err != nil {
		return 0, 0, err
	}
	return len(c), len(p), nil
}

// newHarnessFakeGitHub starts a fake GitHub server in this process,
// closed on test cleanup.
func newHarnessFakeGitHub(t *testing.T) *fakegithub.Server {
	t.Helper()
	srv, err := fakegithub.Listen("127.0.0.1:0", filepath.Join(t.TempDir(), "fakegithub.log.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	return srv
}

// TestShimGitHub_RecognizesExistingCommentAndPR proves the translation
// layer bridges the fake server's shapes to github.Client's real
// recognition paths (spec.md AC2): a pre-seeded comment and pull request
// are found without a second write, while an unseeded marker and branch
// are genuinely created.
func TestShimGitHub_RecognizesExistingCommentAndPR(t *testing.T) {
	ctx := context.Background()
	srv := newHarnessFakeGitHub(t)
	client, err := newHarnessGitHubClient(ctx, srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	gh := &harnessGitHub{client: client, owner: "o", repo: "r", issueNumber: 1}

	marker := github.Marker("run1", "step1", "attempt1")
	if err := seedFakeComment(ctx, srv.URL, "o", "r", 1, marker, "already here"); err != nil {
		t.Fatal(err)
	}
	if err := seedFakePR(ctx, srv.URL, "onrise/run1"); err != nil {
		t.Fatal(err)
	}
	beforeComments, beforePulls, err := fakeCreationCounts(ctx, srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	if _, created, err := gh.PostComment(ctx, "o", "r", 1, "run1", "step1", "attempt1", "already here"); err != nil || created {
		t.Fatalf("created = %v, err = %v, want recognized (created=false)", created, err)
	}
	if pr, err := gh.OpenDraftPR(ctx, "o", "r", "onrise/run1", "main", "title", "body"); err != nil || pr.Head != "onrise/run1" {
		t.Fatalf("pr = %+v, err = %v", pr, err)
	}

	afterComments, afterPulls, err := fakeCreationCounts(ctx, srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if afterComments != beforeComments || afterPulls != beforePulls {
		t.Fatalf("recognized writes still created: comments %d->%d, pulls %d->%d", beforeComments, afterComments, beforePulls, afterPulls)
	}

	if _, created, err := gh.PostComment(ctx, "o", "r", 1, "run2", "step1", "attempt2", "new body"); err != nil || !created {
		t.Fatalf("created = %v, err = %v, want a genuine new comment", created, err)
	}
	if pr, err := gh.OpenDraftPR(ctx, "o", "r", "onrise/run2", "main", "title", "body"); err != nil || pr.Head != "onrise/run2" {
		t.Fatalf("pr = %+v, err = %v", pr, err)
	}
	finalComments, finalPulls, err := fakeCreationCounts(ctx, srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if finalComments != beforeComments+1 || finalPulls != beforePulls+1 {
		t.Fatalf("genuinely new writes did not land: comments %d->%d, pulls %d->%d", beforeComments, finalComments, beforePulls, finalPulls)
	}
}
