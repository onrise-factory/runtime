// Command fakegithub is a fake GitHub server: an HTTP process that records
// every comment, pull request and approval it receives to an on-disk log
// (spike/fakegithub/ghlog) before responding 200, so the log is intact even
// if the server itself is killed and restarted against the same -log path.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"sync"

	"github.com/onrise-factory/runtime/spike/fakegithub/ghlog"
)

type commentPayload struct {
	ID     string `json:"id"`
	Body   string `json:"body"`
	Marker string `json:"marker,omitempty"`
}

type pullRequestPayload struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Body  string `json:"body"`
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

func (s *server) handleComments(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		s.postComment(w, r)
	case http.MethodGet:
		s.getComments(w)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (s *server) postComment(w http.ResponseWriter, r *http.Request) {
	var p commentPayload
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if p.Marker != "" {
		existing, err := s.log.Comments()
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		for _, c := range existing {
			if c.Marker == p.Marker {
				w.WriteHeader(http.StatusConflict)
				return
			}
		}
	}

	rec := ghlog.CommentRecord{ID: p.ID, Body: p.Body, Marker: p.Marker}
	if err := s.log.Append("comment", rec); err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *server) getComments(w http.ResponseWriter) {
	s.mu.Lock()
	defer s.mu.Unlock()
	comments, err := s.log.Comments()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	out := make([]commentPayload, 0, len(comments))
	for _, c := range comments {
		out = append(out, commentPayload{ID: c.ID, Body: c.Body, Marker: c.Marker})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handlePulls(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
		var p pullRequestPayload
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		rec := ghlog.PullRequestRecord{ID: p.ID, Title: p.Title, Body: p.Body}
		if err := s.log.Append("pull_request", rec); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, rec)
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
		var p approvalPayload
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		rec := ghlog.ApprovalRecord{Gate: p.Gate, Attempt: p.Attempt, Approver: p.Approver, Approved: p.Approved}
		if err := s.log.Append("approval", rec); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		writeJSON(w, http.StatusOK, rec)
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

func main() {
	addr := flag.String("addr", "127.0.0.1:8181", "address to listen on")
	logPath := flag.String("log", "", "path to the on-disk log file")
	flag.Parse()

	if *logPath == "" {
		_, _ = fmt.Fprintln(os.Stderr, "fakegithub: -log is required")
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

	if err := http.ListenAndServe(*addr, mux); err != nil { //nolint:gosec // fake test server with no production exposure; timeouts aren't needed for this spike
		_, _ = fmt.Fprintf(os.Stderr, "fakegithub: %v\n", err)
		os.Exit(1)
	}
}
