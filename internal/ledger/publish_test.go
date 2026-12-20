package ledger_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/onrise-factory/runtime/internal/github"
	"github.com/onrise-factory/runtime/internal/ledger"
)

// mustRunGit runs git with args in dir, failing the test on any error.
// Mirrors internal/github's own push_test.go helper of the same name
// (unexported there, so duplicated here rather than imported).
func mustRunGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...) //nolint:gosec // args are this test's own fixed literals
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v (dir=%q) failed: %v\n%s", args, dir, err, out)
	}
	return string(out)
}

// setupWorktreeFixture creates a bare repository and a clone of it with
// "origin" pointed at the bare repo, both on branch, with one commit
// already pushed. Mirrors internal/github's push_test.go setupPushFixture.
func setupWorktreeFixture(t *testing.T, branch string) (bareDir, cloneDir, firstCommit string) {
	t.Helper()
	bareDir = filepath.Join(t.TempDir(), "bare.git")
	mustRunGit(t, "", "init", "--bare", "-b", branch, bareDir)

	cloneDir = t.TempDir()
	mustRunGit(t, "", "init", "-b", branch, cloneDir)
	mustRunGit(t, cloneDir, "config", "user.email", "test@example.com")
	mustRunGit(t, cloneDir, "config", "user.name", "Test")
	mustRunGit(t, cloneDir, "remote", "add", "origin", bareDir)
	if err := os.WriteFile(filepath.Join(cloneDir, "file.txt"), []byte("one\n"), 0o600); err != nil {
		t.Fatalf("write file.txt: %v", err)
	}
	mustRunGit(t, cloneDir, "add", "file.txt")
	mustRunGit(t, cloneDir, "commit", "-m", "initial change commit")
	mustRunGit(t, cloneDir, "push", "origin", branch)
	firstCommit = strings.TrimSpace(mustRunGit(t, cloneDir, "rev-parse", "HEAD"))
	return bareDir, cloneDir, firstCommit
}

// commentRecord is one comment a fakePublishServer has stored.
type commentRecord struct {
	ID   int64
	Body string
}

// fakePublishServer is a minimal GitHub REST stand-in covering only
// what Publish's own calls need: the authenticated-user lookup
// PostComment's marker search makes, and the issue-comments list/create
// endpoints. It is a separate, from-scratch fake rather than a reuse of
// internal/github's own (unexported, test-only) fakeServer, since that
// type is not part of the package's importable surface.
type fakePublishServer struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	comments []commentRecord
	posts    int
}

func newFakePublishServer(t *testing.T) *fakePublishServer {
	t.Helper()
	fs := &fakePublishServer{t: t}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /user", fs.handleUser)
	mux.HandleFunc("GET /repos/{owner}/{repo}/issues/{number}/comments", fs.handleListComments)
	mux.HandleFunc("POST /repos/{owner}/{repo}/issues/{number}/comments", fs.handleCreateComment)
	fs.srv = httptest.NewServer(mux)
	t.Cleanup(fs.srv.Close)
	return fs
}

func (fs *fakePublishServer) URL() string { return fs.srv.URL }

func (fs *fakePublishServer) handleUser(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "login": "onrise-bot"})
}

func (fs *fakePublishServer) handleListComments(w http.ResponseWriter, _ *http.Request) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	type wire struct {
		ID   int64  `json:"id"`
		Body string `json:"body"`
		User struct {
			ID    int64  `json:"id"`
			Login string `json:"login"`
		} `json:"user"`
	}
	out := make([]wire, len(fs.comments))
	for i, c := range fs.comments {
		out[i].ID = c.ID
		out[i].Body = c.Body
		out[i].User.ID = 1
		out[i].User.Login = "onrise-bot"
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (fs *fakePublishServer) handleCreateComment(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Body string `json:"body"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	fs.mu.Lock()
	rec := commentRecord{ID: int64(len(fs.comments) + 1), Body: in.Body}
	fs.comments = append(fs.comments, rec)
	fs.posts++
	fs.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": rec.ID, "body": rec.Body,
		"user": map[string]any{"id": 1, "login": "onrise-bot"},
	})
}

func (fs *fakePublishServer) PostCount() int {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.posts
}

func (fs *fakePublishServer) Comments() []commentRecord {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	out := make([]commentRecord, len(fs.comments))
	copy(out, fs.comments)
	return out
}

// newTestGithubClient builds a *github.Client pointed at srv with a
// fixed test token.
func newTestGithubClient(t *testing.T, srv *fakePublishServer) *github.Client {
	t.Helper()
	c, err := github.New(context.Background(), github.WithBaseURL(srv.URL()), github.WithToken("test-token"))
	if err != nil {
		t.Fatalf("github.New: %v", err)
	}
	return c
}

// signedEnvelopeForCommit builds and signs a minimal valid Statement
// whose subject names changeCommit, the shape Publish's AC1 requires.
func signedEnvelopeForCommit(t *testing.T, signer *fakeSigner, changeCommit string) ledger.Envelope {
	t.Helper()
	in := baseValidInput()
	in.ChangeRefs.Commit = changeCommit
	stmt, err := ledger.Build(in)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	env, err := ledger.Sign(context.Background(), signer, stmt)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	return env
}

func basePublishInput(runID string, seq int, env ledger.Envelope, worktreeDir, branch, changeCommit string) ledger.PublishInput {
	return ledger.PublishInput{
		RunID:        runID,
		Seq:          seq,
		Envelope:     env,
		WorktreeDir:  worktreeDir,
		Branch:       branch,
		ChangeCommit: changeCommit,
		Owner:        "acme",
		Repo:         "widget",
		PRNumber:     7,
		Summary: ledger.PublishSummary{
			Gates: []ledger.GateOutcome{
				{Name: "build", Outcome: "passed"},
				{Name: "test", Outcome: "passed"},
			},
			InputTokens:  100,
			OutputTokens: 50,
			Retries:      0,
			KeyID:        "test-key-1",
		},
		VerifyCommand: "onrise verify evidence/" + runID + "/" + strconv.Itoa(seq) + ".dsse.json --key public-key.hex",
	}
}

func TestPublish_HappyPathCommitsPushesAndComments(t *testing.T) {
	_, cloneDir, changeCommit := setupWorktreeFixture(t, "onrise/run-1")
	signer := realKeyIDSigner(t)
	env := signedEnvelopeForCommit(t, signer, changeCommit)

	srv := newFakePublishServer(t)
	gh := newTestGithubClient(t, srv)
	w, err := ledger.NewWriter(ledger.WithHome(t.TempDir()))
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}

	in := basePublishInput("run-1", 0, env, cloneDir, "onrise/run-1", changeCommit)

	result, err := ledger.Publish(context.Background(), w, gh, in)
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if !result.LocalFileWritten {
		t.Error("LocalFileWritten = false, want true")
	}
	if !result.CommitCreated {
		t.Error("CommitCreated = false, want true")
	}
	if !result.CommentPosted {
		t.Error("CommentPosted = false, want true")
	}
	if result.CommitSHA == "" {
		t.Fatal("CommitSHA is empty")
	}

	// Exactly one new commit exists on the branch, parent is the
	// change commit.
	log := mustRunGit(t, cloneDir, "log", "--format=%H", changeCommit+".."+result.CommitSHA)
	commits := strings.Fields(log)
	if len(commits) != 1 {
		t.Fatalf("commits between change commit and evidence commit = %v, want exactly 1", commits)
	}
	parent := strings.TrimSpace(mustRunGit(t, cloneDir, "rev-parse", result.CommitSHA+"^"))
	if parent != changeCommit {
		t.Errorf("evidence commit's parent = %q, want %q", parent, changeCommit)
	}

	// The commit's file matches the envelope's bytes exactly.
	wantData, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	gotFile, err := os.ReadFile(filepath.Join(cloneDir, "evidence", "run-1", "0.dsse.json")) //nolint:gosec // cloneDir is this test's own setupWorktreeFixture clone under t.TempDir()
	if err != nil {
		t.Fatalf("read evidence file: %v", err)
	}
	if string(gotFile) != string(wantData) {
		t.Errorf("committed file bytes differ from the envelope's own encoding")
	}

	// The remote (bare repo) now has the evidence commit pushed.
	remoteTip := strings.TrimSpace(mustRunGit(t, cloneDir, "ls-remote", "origin", "refs/heads/onrise/run-1"))
	if !strings.HasPrefix(remoteTip, result.CommitSHA) {
		t.Errorf("remote tip = %q, want it to start with %q", remoteTip, result.CommitSHA)
	}

	// Exactly one POST to the comments endpoint, with the expected
	// VerifyCommand string and every GateOutcome name.
	if got := srv.PostCount(); got != 1 {
		t.Fatalf("PostCount = %d, want 1", got)
	}
	comments := srv.Comments()
	if len(comments) != 1 {
		t.Fatalf("len(comments) = %d, want 1", len(comments))
	}
	body := comments[0].Body
	if !strings.Contains(body, in.VerifyCommand) {
		t.Errorf("comment body = %q, want it to contain VerifyCommand %q", body, in.VerifyCommand)
	}
	for _, g := range in.Summary.Gates {
		if !strings.Contains(body, g.Name) {
			t.Errorf("comment body = %q, want it to contain gate name %q", body, g.Name)
		}
	}
}

// TestPublish_CalledTwiceLeavesOneFileOneCommitOneComment proves AC4's
// first half (owner decision 3A): calling Publish twice with identical
// input never repeats any of its three repo-visible effects.
func TestPublish_CalledTwiceLeavesOneFileOneCommitOneComment(t *testing.T) {
	_, cloneDir, changeCommit := setupWorktreeFixture(t, "onrise/run-2")
	signer := realKeyIDSigner(t)
	env := signedEnvelopeForCommit(t, signer, changeCommit)

	srv := newFakePublishServer(t)
	gh := newTestGithubClient(t, srv)
	w, err := ledger.NewWriter(ledger.WithHome(t.TempDir()))
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}

	in := basePublishInput("run-2", 0, env, cloneDir, "onrise/run-2", changeCommit)

	first, err := ledger.Publish(context.Background(), w, gh, in)
	if err != nil {
		t.Fatalf("first Publish: %v", err)
	}
	second, err := ledger.Publish(context.Background(), w, gh, in)
	if err != nil {
		t.Fatalf("second Publish: %v", err)
	}

	if second.LocalFileWritten {
		t.Error("second call: LocalFileWritten = true, want false")
	}
	if second.CommitCreated {
		t.Error("second call: CommitCreated = true, want false")
	}
	if second.CommentPosted {
		t.Error("second call: CommentPosted = true, want false")
	}
	if second.CommitSHA != first.CommitSHA {
		t.Errorf("CommitSHA changed between calls: %q vs %q", first.CommitSHA, second.CommitSHA)
	}

	log := mustRunGit(t, cloneDir, "log", "--format=%H", changeCommit+".."+second.CommitSHA)
	if commits := strings.Fields(log); len(commits) != 1 {
		t.Fatalf("commits on top of the change commit = %v, want exactly 1", commits)
	}
	if got := srv.PostCount(); got != 1 {
		t.Fatalf("PostCount = %d, want 1 (idempotent across two Publish calls)", got)
	}

	remoteTip := strings.TrimSpace(mustRunGit(t, cloneDir, "ls-remote", "origin", "refs/heads/onrise/run-2"))
	if !strings.HasPrefix(remoteTip, second.CommitSHA) {
		t.Errorf("remote tip = %q, want it to start with %q", remoteTip, second.CommitSHA)
	}
}

// TestPublish_KillAfterPushConvergesOnRerun proves AC4's second half: a
// kill between the push and recording it is simulated by running
// Publish's own three steps one short of a full call — write, commit,
// push — then calling Publish in full with the same input, which must
// converge without repeating anything already done.
func TestPublish_KillAfterPushConvergesOnRerun(t *testing.T) {
	_, cloneDir, changeCommit := setupWorktreeFixture(t, "onrise/run-3")
	signer := realKeyIDSigner(t)
	env := signedEnvelopeForCommit(t, signer, changeCommit)
	envelopeData, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}

	srv := newFakePublishServer(t)
	gh := newTestGithubClient(t, srv)
	w, err := ledger.NewWriter(ledger.WithHome(t.TempDir()))
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}

	if _, err := w.Write("run-3", 0, env); err != nil {
		t.Fatalf("Write: %v", err)
	}
	evidenceSHA, err := github.CommitFile(cloneDir, "evidence/run-3/0.dsse.json", envelopeData, "chore(evidence): publish run-3 seq 0", "Onrise-Evidence", "run-3/0")
	if err != nil {
		t.Fatalf("CommitFile: %v", err)
	}
	if err := gh.Push(context.Background(), cloneDir, "onrise/run-3", changeCommit); err != nil {
		t.Fatalf("Push: %v", err)
	}

	in := basePublishInput("run-3", 0, env, cloneDir, "onrise/run-3", changeCommit)
	result, err := ledger.Publish(context.Background(), w, gh, in)
	if err != nil {
		t.Fatalf("Publish: %v", err)
	}

	if result.LocalFileWritten {
		t.Error("LocalFileWritten = true, want false (already written before the simulated kill)")
	}
	if result.CommitCreated {
		t.Error("CommitCreated = true, want false (already committed before the simulated kill)")
	}
	if result.CommitSHA != evidenceSHA {
		t.Errorf("CommitSHA = %q, want %q", result.CommitSHA, evidenceSHA)
	}
	if !result.CommentPosted {
		t.Error("CommentPosted = false, want true (the one effect not yet done before the simulated kill)")
	}
	if got := srv.PostCount(); got != 1 {
		t.Fatalf("PostCount = %d, want 1", got)
	}
}

// TestPublish_RefusesUnknownRemoteTip proves that Publish never pushes
// or comments over a remote branch tip it does not recognize as either
// the evidence commit or the change commit (design.md's Gate-2 lease
// fix): another actor advances the branch past the change commit, and
// Publish must abort before pushing or commenting.
func TestPublish_RefusesUnknownRemoteTip(t *testing.T) {
	bareDir, cloneDir, changeCommit := setupWorktreeFixture(t, "onrise/run-4")
	signer := realKeyIDSigner(t)
	env := signedEnvelopeForCommit(t, signer, changeCommit)

	other := t.TempDir()
	mustRunGit(t, "", "clone", "--branch", "onrise/run-4", bareDir, other)
	mustRunGit(t, other, "config", "user.email", "test@example.com")
	mustRunGit(t, other, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(other, "file.txt"), []byte("two\n"), 0o600); err != nil {
		t.Fatalf("write file.txt: %v", err)
	}
	mustRunGit(t, other, "commit", "-am", "someone else's change")
	mustRunGit(t, other, "push", "origin", "onrise/run-4")
	advancedTip := strings.TrimSpace(mustRunGit(t, other, "rev-parse", "HEAD"))

	srv := newFakePublishServer(t)
	gh := newTestGithubClient(t, srv)
	w, err := ledger.NewWriter(ledger.WithHome(t.TempDir()))
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}

	in := basePublishInput("run-4", 0, env, cloneDir, "onrise/run-4", changeCommit)
	if _, err := ledger.Publish(context.Background(), w, gh, in); err == nil {
		t.Fatal("Publish: want error, got nil")
	}

	remoteTip := strings.TrimSpace(mustRunGit(t, cloneDir, "ls-remote", "origin", "refs/heads/onrise/run-4"))
	if !strings.HasPrefix(remoteTip, advancedTip) {
		t.Errorf("remote tip = %q, want unchanged %q", remoteTip, advancedTip)
	}
	if got := srv.PostCount(); got != 0 {
		t.Errorf("PostCount = %d, want 0 (no comment should be posted)", got)
	}
}

// TestPublish_RejectsMismatchedExistingEvidence proves Publish never
// treats a same-named effect as "already done" just because it exists:
// an existing local file or evidence commit with different bytes than
// this call's envelope must make Publish fail rather than silently
// accept the mismatch.
func TestPublish_RejectsMismatchedExistingEvidence(t *testing.T) {
	t.Run("local file bytes differ", func(t *testing.T) {
		_, cloneDir, changeCommit := setupWorktreeFixture(t, "onrise/run-5")
		signer := realKeyIDSigner(t)
		env := signedEnvelopeForCommit(t, signer, changeCommit)

		srv := newFakePublishServer(t)
		gh := newTestGithubClient(t, srv)
		w, err := ledger.NewWriter(ledger.WithHome(t.TempDir()))
		if err != nil {
			t.Fatalf("NewWriter: %v", err)
		}

		other := realKeyIDSigner(t)
		otherEnv := signedEnvelopeForCommit(t, other, changeCommit)
		if _, err := w.Write("run-5", 0, otherEnv); err != nil {
			t.Fatalf("Write (pre-seed): %v", err)
		}

		in := basePublishInput("run-5", 0, env, cloneDir, "onrise/run-5", changeCommit)
		if _, err := ledger.Publish(context.Background(), w, gh, in); err == nil {
			t.Fatal("Publish: want error, got nil")
		}
		if got := srv.PostCount(); got != 0 {
			t.Errorf("PostCount = %d, want 0", got)
		}
	})

	t.Run("existing commit trailer has mismatched bytes", func(t *testing.T) {
		_, cloneDir, changeCommit := setupWorktreeFixture(t, "onrise/run-6")
		signer := realKeyIDSigner(t)
		env := signedEnvelopeForCommit(t, signer, changeCommit)

		srv := newFakePublishServer(t)
		gh := newTestGithubClient(t, srv)
		w, err := ledger.NewWriter(ledger.WithHome(t.TempDir()))
		if err != nil {
			t.Fatalf("NewWriter: %v", err)
		}

		wrongData := []byte(`{"different":"bytes"}`)
		if _, err := github.CommitFile(cloneDir, "evidence/run-6/0.dsse.json", wrongData, "chore(evidence): publish run-6 seq 0", "Onrise-Evidence", "run-6/0"); err != nil {
			t.Fatalf("CommitFile (pre-seed): %v", err)
		}

		in := basePublishInput("run-6", 0, env, cloneDir, "onrise/run-6", changeCommit)
		if _, err := ledger.Publish(context.Background(), w, gh, in); err == nil {
			t.Fatal("Publish: want error, got nil")
		}
		if got := srv.PostCount(); got != 0 {
			t.Errorf("PostCount = %d, want 0", got)
		}
	})
}

// TestPublish_RejectsSubjectMismatch proves Publish checks the signed
// envelope's own subject before taking any effect: an envelope whose
// subject[0].digest.gitCommit does not name in.ChangeCommit must be
// refused outright, with no local file, no commit, no push and no
// comment — never published as if it were evidence for a change it
// does not actually name.
func TestPublish_RejectsSubjectMismatch(t *testing.T) {
	_, cloneDir, changeCommit := setupWorktreeFixture(t, "onrise/run-7")
	signer := realKeyIDSigner(t)

	// The envelope's subject names a different commit than the
	// worktree's actual change commit.
	const wrongCommit = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	env := signedEnvelopeForCommit(t, signer, wrongCommit)

	srv := newFakePublishServer(t)
	gh := newTestGithubClient(t, srv)
	home := t.TempDir()
	w, err := ledger.NewWriter(ledger.WithHome(home))
	if err != nil {
		t.Fatalf("NewWriter: %v", err)
	}

	in := basePublishInput("run-7", 0, env, cloneDir, "onrise/run-7", changeCommit)
	if _, err := ledger.Publish(context.Background(), w, gh, in); err == nil {
		t.Fatal("Publish: want error, got nil")
	}

	if _, err := os.Stat(filepath.Join(home, "evidence", "run-7", "0.dsse.json")); err == nil {
		t.Error("local evidence file was written despite the subject mismatch")
	}
	log := mustRunGit(t, cloneDir, "log", "--format=%H", "HEAD")
	if commits := strings.Fields(log); len(commits) != 1 {
		t.Errorf("commits on branch = %v, want still just the one change commit", commits)
	}
	remoteTip := strings.TrimSpace(mustRunGit(t, cloneDir, "ls-remote", "origin", "refs/heads/onrise/run-7"))
	if !strings.HasPrefix(remoteTip, changeCommit) {
		t.Errorf("remote tip = %q, want unchanged %q", remoteTip, changeCommit)
	}
	if got := srv.PostCount(); got != 0 {
		t.Errorf("PostCount = %d, want 0", got)
	}
}
