// Command fakegithub is a fake GitHub server: an HTTP process that records
// every comment, pull request and approval it receives to an on-disk log
// (spike/fakegithub/ghlog) before responding 200, so the log is intact even
// if the server itself is killed and restarted against the same -log path.
//
// It behaves like real GitHub in one important way: it has no notion of a
// hidden marker or of "duplicate" anything. It stores whatever it is given.
// Detecting a duplicate marker or a branch with more than one pull request
// is harness.CheckI1's job, reading the log afterward — not this server's.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"sync"

	"github.com/onrise-factory/runtime/spike/fakegithub/ghlog"
)

// maxBodyBytes bounds every request body this server accepts, matching
// ghlog.MaxRecordBytes so a record at the limit is always readable back
// without retuning the log's own scan buffer separately.
const maxBodyBytes = ghlog.MaxRecordBytes

type commentPayload struct {
	ID   string `json:"id"`
	Body string `json:"body"`
}

type pullRequestPayload struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Body   string `json:"body"`
	Branch string `json:"branch,omitempty"`
}

type approvalPayload struct {
	Gate     string `json:"gate"`
	Attempt  string `json:"attempt"`
	Approver string `json:"approver"`
	Approved bool   `json:"approved"`
}

type server struct {
	mu  sync.Mutex
	log *ghlog.Log
}

// decodeBody reads and JSON-decodes r's body into a fresh T, capped at
// maxBodyBytes. On failure it writes an error status and returns ok=false;
// the caller should return immediately without writing anything else.
func decodeBody[T any](w http.ResponseWriter, r *http.Request) (T, bool) {
	var v T
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return v, false
	}
	return v, true
}

// appendAndRespond stores rec under kind and writes it back as the
// response, or a 500 if the append fails. Callers hold s.mu.
func (s *server) appendAndRespond(w http.ResponseWriter, kind string, rec any) {
	if err := s.log.Append(kind, rec); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *server) handleComments(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		p, ok := decodeBody[commentPayload](w, r)
		if !ok {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.appendAndRespond(w, "comment", ghlog.CommentRecord{ID: p.ID, Body: p.Body})
	case http.MethodGet:
		s.mu.Lock()
		defer s.mu.Unlock()
		comments, err := s.log.Comments()
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		out := make([]commentPayload, 0, len(comments))
		for _, c := range comments {
			out = append(out, commentPayload{ID: c.ID, Body: c.Body})
		}
		writeJSON(w, http.StatusOK, out)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *server) handlePulls(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		p, ok := decodeBody[pullRequestPayload](w, r)
		if !ok {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.appendAndRespond(w, "pull_request", ghlog.PullRequestRecord{ID: p.ID, Title: p.Title, Body: p.Body, Branch: p.Branch})
	case http.MethodGet:
		s.mu.Lock()
		defer s.mu.Unlock()
		prs, err := s.log.PullRequests()
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, prs)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *server) handleApprovals(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		p, ok := decodeBody[approvalPayload](w, r)
		if !ok {
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.appendAndRespond(w, "approval", ghlog.ApprovalRecord{Gate: p.Gate, Attempt: p.Attempt, Approver: p.Approver, Approved: p.Approved})
	case http.MethodGet:
		s.mu.Lock()
		defer s.mu.Unlock()
		approvals, err := s.log.Approvals()
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, approvals)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("encode response: %v", err)
	}
}

// loopbackOnly rejects any -addr whose host is not localhost or a loopback
// IP, so this fake test server can never be reached from outside the
// machine it runs on.
func loopbackOnly(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid -addr %q: %w", addr, err)
	}
	if host == "localhost" {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("-addr %q does not bind to loopback only; use 127.0.0.1 or ::1", addr)
	}
	return nil
}

func main() {
	addr := flag.String("addr", "127.0.0.1:8181", "address to listen on (must be loopback)")
	logPath := flag.String("log", "", "path to the on-disk log file")
	flag.Parse()

	if *logPath == "" {
		_, _ = fmt.Fprintln(os.Stderr, "fakegithub: -log is required")
		os.Exit(2)
	}
	if err := loopbackOnly(*addr); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "fakegithub: %v\n", err)
		os.Exit(2)
	}

	l, err := ghlog.Open(*logPath)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "fakegithub: open log: %v\n", err)
		os.Exit(1)
	}
	defer func() { _ = l.Close() }()

	s := &server{log: l}
	mux := http.NewServeMux()
	mux.HandleFunc("/comments", s.handleComments)
	mux.HandleFunc("/pulls", s.handlePulls)
	mux.HandleFunc("/approvals", s.handleApprovals)

	if err := http.ListenAndServe(*addr, mux); err != nil { //nolint:gosec // loopbackOnly above already rejects any non-loopback bind; this is a fake test server with no production exposure
		_, _ = fmt.Fprintf(os.Stderr, "fakegithub: %v\n", err)
		os.Exit(1)
	}
}
