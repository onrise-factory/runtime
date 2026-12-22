package isolation

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"

	"github.com/onrise-factory/runtime/internal/github"
	"github.com/onrise-factory/runtime/internal/pipeline"
)

// fakeGitHubAdapter is a pipeline.GitHub that talks to a real
// fakegithub.Server directly, rather than through github.Client's own
// HTTP shape: this suite only needs to confirm a pull request and a
// comment were recorded, never github.Client's own idempotent-lookup
// behavior (exercised elsewhere).
type fakeGitHubAdapter struct{ addr string }

var _ pipeline.GitHub = fakeGitHubAdapter{}

func (fakeGitHubAdapter) Push(ctx context.Context, dir, branch, _ string) error {
	cmd := exec.CommandContext(ctx, "git", "-C", dir, "push", "origin", branch+":"+branch) //nolint:gosec // disposable local origin, test-owned
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("isolation: local push: %w: %s", err, out)
	}
	return nil
}

func (a fakeGitHubAdapter) postJSON(ctx context.Context, path string, body any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.addr+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("isolation: %s: unexpected status %d", path, resp.StatusCode)
	}
	return nil
}

func (a fakeGitHubAdapter) OpenDraftPR(ctx context.Context, _, _, head, _, title, body string) (github.PullRequest, error) {
	payload := struct {
		ID     string `json:"id"`
		Title  string `json:"title"`
		Body   string `json:"body"`
		Branch string `json:"branch,omitempty"`
	}{ID: "pr-" + head, Title: title, Body: body, Branch: head}
	if err := a.postJSON(ctx, "/pulls", payload); err != nil {
		return github.PullRequest{}, err
	}
	return github.PullRequest{Head: head, State: "open", Draft: true}, nil
}

func (a fakeGitHubAdapter) PostComment(ctx context.Context, _, _ string, _ int, _, _, _, body string) (github.Comment, bool, error) {
	payload := struct {
		ID   string `json:"id"`
		Body string `json:"body"`
	}{ID: "comment-" + body, Body: body}
	if err := a.postJSON(ctx, "/comments", payload); err != nil {
		return github.Comment{}, false, err
	}
	return github.Comment{}, true, nil
}
