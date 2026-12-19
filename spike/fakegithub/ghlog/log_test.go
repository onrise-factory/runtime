package ghlog

import (
	"path/filepath"
	"testing"
)

func TestLog_AppendComment_ThenComments_ReturnsIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gh.log.jsonl")
	log, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = log.Close() }()

	want := CommentRecord{ID: "c1", Body: "hello <!-- marker:abc -->"}
	if err := log.Append("comment", want); err != nil {
		t.Fatalf("Append: %v", err)
	}

	comments, err := log.Comments()
	if err != nil {
		t.Fatalf("Comments: %v", err)
	}
	if len(comments) != 1 {
		t.Fatalf("len(comments) = %d, want 1", len(comments))
	}
	if comments[0] != want {
		t.Errorf("comments[0] = %+v, want %+v", comments[0], want)
	}
}

func TestLog_Reopen_AfterClose_ReadsSameRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gh.log.jsonl")
	log, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	want := CommentRecord{ID: "c1", Body: "first"}
	if err := log.Append("comment", want); err != nil {
		t.Fatalf("Append: %v", err)
	}
	if err := log.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("reopen Open: %v", err)
	}
	defer func() { _ = reopened.Close() }()

	comments, err := reopened.Comments()
	if err != nil {
		t.Fatalf("Comments: %v", err)
	}
	if len(comments) != 1 || comments[0] != want {
		t.Errorf("comments = %+v, want [%+v]", comments, want)
	}
}

func TestLog_AppendComment_WithMarker_RoundTrips(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gh.log.jsonl")
	log, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = log.Close() }()

	want := CommentRecord{ID: "c1", Body: "hello", Marker: "abc123"}
	if err := log.Append("comment", want); err != nil {
		t.Fatalf("Append: %v", err)
	}

	comments, err := log.Comments()
	if err != nil {
		t.Fatalf("Comments: %v", err)
	}
	if len(comments) != 1 || comments[0].Marker != "abc123" {
		t.Errorf("comments = %+v, want marker=abc123", comments)
	}
}

func TestLog_AppendPullRequest_WithBranch_RoundTrips(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gh.log.jsonl")
	log, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = log.Close() }()

	want := PullRequestRecord{ID: "pr1", Title: "t", Body: "b", Branch: "feat/x"}
	if err := log.Append("pull_request", want); err != nil {
		t.Fatalf("Append: %v", err)
	}

	prs, err := log.PullRequests()
	if err != nil {
		t.Fatalf("PullRequests: %v", err)
	}
	if len(prs) != 1 || prs[0].Branch != "feat/x" {
		t.Errorf("prs = %+v, want branch=feat/x", prs)
	}
}

func TestLog_Approvals_And_PullRequests_RoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gh.log.jsonl")
	log, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer func() { _ = log.Close() }()

	wantApproval := ApprovalRecord{Gate: "g1", Attempt: "a1", Approver: "alice", Approved: true}
	wantPR := PullRequestRecord{ID: "pr1", Title: "t", Body: "b"}

	if err := log.Append("approval", wantApproval); err != nil {
		t.Fatalf("Append approval: %v", err)
	}
	if err := log.Append("pull_request", wantPR); err != nil {
		t.Fatalf("Append pull_request: %v", err)
	}

	approvals, err := log.Approvals()
	if err != nil {
		t.Fatalf("Approvals: %v", err)
	}
	if len(approvals) != 1 || approvals[0] != wantApproval {
		t.Errorf("approvals = %+v, want [%+v]", approvals, wantApproval)
	}

	prs, err := log.PullRequests()
	if err != nil {
		t.Fatalf("PullRequests: %v", err)
	}
	if len(prs) != 1 || prs[0] != wantPR {
		t.Errorf("pull requests = %+v, want [%+v]", prs, wantPR)
	}
}
