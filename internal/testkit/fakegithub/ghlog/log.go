// Package ghlog implements the fake GitHub server's on-disk log: every
// comment, pull request and approval it receives, appended as one JSON line
// each and fsync'd before the server responds, so the log is intact even if
// the server process itself is killed and restarted.
package ghlog

import (
	"bufio"
	"encoding/json"
	"os"
	"strings"
)

// CommentRecord is one comment the fake GitHub server received. A hidden
// marker, if the poster embedded one, lives inside Body using the
// `<!-- marker:VALUE -->` convention (see harness.ExtractMarker) — exactly
// as it would on real GitHub, which knows nothing about markers as a
// separate field.
//
// Repo and Issue are set for comments posted to a repository's issue
// ("owner/name" and the issue number); they are empty otherwise.
type CommentRecord struct {
	ID    string `json:"id"`
	Body  string `json:"body"`
	Repo  string `json:"repo,omitempty"`
	Issue string `json:"issue,omitempty"`
}

// ApprovalRecord is one approval decision the fake GitHub server received.
type ApprovalRecord struct {
	Gate     string `json:"gate"`
	Attempt  string `json:"attempt"`
	Approver string `json:"approver"`
	Approved bool   `json:"approved"`
}

// PullRequestRecord is one pull request the fake GitHub server received.
// Branch, if set, is the branch it was opened from, so a branch that
// accumulates more than one pull request can be detected.
type PullRequestRecord struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	Branch string `json:"branch,omitempty"`
}

// entry is the on-disk envelope: one per line, tagging the record's kind so
// it can be filtered back out by Comments/Approvals/PullRequests.
type entry struct {
	Kind   string          `json:"kind"`
	Record json.RawMessage `json:"record"`
}

const (
	kindComment     = "comment"
	kindApproval    = "approval"
	kindPullRequest = "pull_request"
)

// MaxRecordBytes is the largest single record (comment body, approval or
// pull request) the log, and anything writing to it over HTTP, will accept.
// The scan buffer below is sized with headroom over this for the JSON
// envelope, so a record at the limit always reads back whole instead of
// hitting bufio.Scanner's much smaller default 64KiB token limit.
const MaxRecordBytes = 256 * 1024

const scanBufferBytes = MaxRecordBytes + 4096

// Log is an append-only, line-delimited JSON log file. The zero value is not
// usable; construct one with Open.
type Log struct {
	path string
	f    *os.File
}

// Open opens path for appending, creating it (and any record already in it)
// if it does not exist yet. The file is opened 0o600, since it is state
// under ONRISE_HOME, not a committed artifact.
func Open(path string) (*Log, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o600) //nolint:gosec // path is a harness-controlled log path under ONRISE_HOME, never external input
	if err != nil {
		return nil, err
	}
	return &Log{path: path, f: f}, nil
}

// Close closes the underlying file.
func (l *Log) Close() error {
	return l.f.Close()
}

// Append writes one line recording v under kind, fsyncing before it
// returns.
func (l *Log) Append(kind string, v any) error {
	record, err := json.Marshal(v)
	if err != nil {
		return err
	}
	line, err := json.Marshal(entry{Kind: kind, Record: record})
	if err != nil {
		return err
	}
	line = append(line, '\n')
	if _, err := l.f.Write(line); err != nil {
		return err
	}
	return l.f.Sync()
}

// Comments returns every CommentRecord appended so far, re-reading the file
// from the start.
func (l *Log) Comments() ([]CommentRecord, error) {
	var out []CommentRecord
	err := l.scan(kindComment, func(raw json.RawMessage) error {
		var rec CommentRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			return err
		}
		out = append(out, rec)
		return nil
	})
	return out, err
}

// CommentsWithMarker returns the comments on repo whose body contains
// marker, in the order they were received. An empty marker matches none.
func (l *Log) CommentsWithMarker(repo, marker string) ([]CommentRecord, error) {
	all, err := l.Comments()
	if err != nil || marker == "" {
		return nil, err
	}
	var out []CommentRecord
	for _, c := range all {
		if c.Repo == repo && strings.Contains(c.Body, marker) {
			out = append(out, c)
		}
	}
	return out, nil
}

// Approvals returns every ApprovalRecord appended so far, re-reading the
// file from the start.
func (l *Log) Approvals() ([]ApprovalRecord, error) {
	var out []ApprovalRecord
	err := l.scan(kindApproval, func(raw json.RawMessage) error {
		var rec ApprovalRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			return err
		}
		out = append(out, rec)
		return nil
	})
	return out, err
}

// PullRequests returns every PullRequestRecord appended so far, re-reading
// the file from the start.
func (l *Log) PullRequests() ([]PullRequestRecord, error) {
	var out []PullRequestRecord
	err := l.scan(kindPullRequest, func(raw json.RawMessage) error {
		var rec PullRequestRecord
		if err := json.Unmarshal(raw, &rec); err != nil {
			return err
		}
		out = append(out, rec)
		return nil
	})
	return out, err
}

func (l *Log) scan(wantKind string, visit func(json.RawMessage) error) error {
	f, err := os.Open(l.path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 4096), scanBufferBytes)
	for scanner.Scan() {
		var e entry
		if err := json.Unmarshal(scanner.Bytes(), &e); err != nil {
			return err
		}
		if e.Kind != wantKind {
			continue
		}
		if err := visit(e.Record); err != nil {
			return err
		}
	}
	return scanner.Err()
}
