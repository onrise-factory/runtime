// Package fakegithub is a fake GitHub server shared by tests. Run is
// importable so a test binary (for example spike/cmd/recovery, via argv0
// dispatch) can play the server itself, Listen starts it in-process, and
// cmd/fakegithub is a thin wrapper that builds it as its own binary.
package fakegithub

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/onrise-factory/runtime/internal/testkit/fakegithub/ghlog"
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

// handleIssueComment stores a comment posted to one issue of a repository,
// as POST /repos/{owner}/{repo}/issues/{number}/comments does on GitHub.
func (s *server) handleIssueComment(w http.ResponseWriter, r *http.Request) {
	p, ok := decodeBody[commentPayload](w, r)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.appendAndRespond(w, "comment", ghlog.CommentRecord{
		ID: p.ID, Body: p.Body, Repo: r.PathValue("owner") + "/" + r.PathValue("repo"), Issue: r.PathValue("number"),
	})
}

// handleRepoComments lists a repository's issue comments, as
// GET /repos/{owner}/{repo}/issues/comments does on GitHub. With a marker
// query parameter it returns only the comments whose body contains it, so
// a caller can check whether a hidden marker was already posted.
func (s *server) handleRepoComments(w http.ResponseWriter, r *http.Request) {
	repo := r.PathValue("owner") + "/" + r.PathValue("repo")
	s.mu.Lock()
	defer s.mu.Unlock()
	var comments []ghlog.CommentRecord
	var err error
	if marker, ok := r.URL.Query()["marker"]; ok {
		comments, err = s.log.CommentsWithMarker(repo, strings.Join(marker, ""))
	} else {
		comments, err = s.log.Comments()
		comments = onRepo(comments, repo)
	}
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	if comments == nil {
		comments = []ghlog.CommentRecord{}
	}
	writeJSON(w, http.StatusOK, comments)
}

func onRepo(comments []ghlog.CommentRecord, repo string) []ghlog.CommentRecord {
	var out []ghlog.CommentRecord
	for _, c := range comments {
		if c.Repo == repo {
			out = append(out, c)
		}
	}
	return out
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

// Run implements the fakegithub binary's behavior against args (excluding
// the program name): an HTTP process that records every comment, pull
// request and approval it receives to an on-disk log (ghlog) before
// responding 200, so the log is intact even if the server itself is
// killed and restarted against the same -log path. It blocks, serving
// HTTP, until the listener fails; errors go to stderr.
func Run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("fakegithub", flag.ContinueOnError)
	fs.SetOutput(stderr)
	addr := fs.String("addr", "127.0.0.1:8181", "address to listen on (must be loopback)")
	logPath := fs.String("log", "", "path to the on-disk log file")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	if *logPath == "" {
		_, _ = fmt.Fprintln(stderr, "fakegithub: -log is required")
		return 2
	}
	if err := loopbackOnly(*addr); err != nil {
		_, _ = fmt.Fprintf(stderr, "fakegithub: %v\n", err)
		return 2
	}

	l, err := ghlog.Open(*logPath)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "fakegithub: open log: %v\n", err)
		return 1
	}
	defer func() { _ = l.Close() }()

	if err := http.ListenAndServe(*addr, newHandler(l)); err != nil { //nolint:gosec // loopbackOnly above already rejects any non-loopback bind; this is a fake test server with no production exposure
		_, _ = fmt.Fprintf(stderr, "fakegithub: %v\n", err)
		return 1
	}
	return 0
}

func newHandler(l *ghlog.Log) http.Handler {
	s := &server{log: l}
	mux := http.NewServeMux()
	mux.HandleFunc("/comments", s.handleComments)
	mux.HandleFunc("/pulls", s.handlePulls)
	mux.HandleFunc("/approvals", s.handleApprovals)
	mux.HandleFunc("POST /repos/{owner}/{repo}/issues/{number}/comments", s.handleIssueComment)
	mux.HandleFunc("GET /repos/{owner}/{repo}/issues/comments", s.handleRepoComments)
	return mux
}

// Server is a fake GitHub server running in the calling process.
type Server struct {
	// URL is the server's base URL, for example http://127.0.0.1:41234.
	URL string
	// Log is the server's on-disk log, for reading back what it received.
	Log *ghlog.Log

	srv *http.Server
}

// Listen starts a fake GitHub server in this process on addr, which must be
// a loopback address ("127.0.0.1:0" picks a free port), recording to the
// log at logPath. Stop it with Close.
func Listen(addr, logPath string) (*Server, error) {
	if err := loopbackOnly(addr); err != nil {
		return nil, err
	}
	l, err := ghlog.Open(logPath)
	if err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		_ = l.Close()
		return nil, err
	}
	srv := &http.Server{Handler: newHandler(l), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	return &Server{URL: "http://" + ln.Addr().String(), Log: l, srv: srv}, nil
}

// Close stops the server, closing its listener and every open connection,
// then closes its log.
func (s *Server) Close() error {
	err := s.srv.Close()
	if lerr := s.Log.Close(); err == nil {
		err = lerr
	}
	return err
}
