package dbos

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/onrise-factory/runtime/spike/harness"
)

// commentDTO mirrors spike/harness/stub's own wire shape for the fake
// GitHub HTTP server.
type commentDTO struct {
	ID   string `json:"id"`
	Body string `json:"body"`
}

func postCommentHTTP(addr, id, body string) error {
	b, err := json.Marshal(commentDTO{ID: id, Body: body})
	if err != nil {
		return err
	}
	resp, err := http.Post(addr+"/comments", "application/json", bytes.NewReader(b)) //nolint:gosec // addr is the harness-controlled fake GitHub address, never external input
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("POST %s/comments: status %d", addr, resp.StatusCode)
	}
	return nil
}

func getCommentsHTTP(addr string) ([]commentDTO, error) {
	resp, err := http.Get(addr + "/comments") //nolint:gosec // addr is the harness-controlled fake GitHub address, never external input
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var out []commentDTO
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func markerAlreadyPostedHTTP(addr, m string) (bool, error) {
	comments, err := getCommentsHTTP(addr)
	if err != nil {
		return false, err
	}
	for _, c := range comments {
		if harness.ExtractMarker(c.Body) == m {
			return true, nil
		}
	}
	return false, nil
}

func marker(run harness.RunSpec) string {
	return run.RunID + "/" + run.Step + "/" + run.AttemptID
}

// postCommentStep posts run's result comment, checking GitHub for the
// marker first (markerAlreadyPostedHTTP) rather than relying only on
// DBOS's own step checkpoint: a kill landing after the POST succeeds but
// before DBOS's checkpoint for this step commits would otherwise re-run
// this function on replay and double-post (research.md's "Consequence"
// paragraph; the same race spike/harness/stub's checkMarkerBeforePosting
// exists to close). env.Announce(K4) fires here, inside the step, right
// after the POST is confirmed accepted -- a fact already true on disk
// regardless of DBOS's own checkpoint (Assumption 4/5).
func postCommentStep(env *harness.Env, run harness.RunSpec) (string, error) {
	m := marker(run)
	already, err := markerAlreadyPostedHTTP(env.GitHubAddr, m)
	if err != nil {
		return "", err
	}
	if !already {
		body := fmt.Sprintf("result for %s <!-- onrise:%s -->", run.AttemptID, m)
		if err := postCommentHTTP(env.GitHubAddr, run.AttemptID, body); err != nil {
			return "", err
		}
	}
	if err := env.Announce(harness.KillPoint("K4")); err != nil {
		return "", err
	}
	return m, nil
}
