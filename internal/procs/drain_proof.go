//go:build linux || darwin

package procs

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/onrise-factory/runtime/internal/ownership"
)

// drainProofSocketName is the fixed name of the drain-proof listener this
// helper opens inside a fenced attempt's own directory -- a sibling of
// ownership's own lock and record files, never written or read by that
// package.
const drainProofSocketName = "procs-drain.sock"

// drainProofIOTimeout bounds a single query's read/write; a slow or stalled
// client never holds the helper's listener goroutine past this.
const drainProofIOTimeout = 2 * time.Second

// drainProofGrace is how much longer, after this helper's own lifecycle has
// concluded (killAndConfirmAgent has already returned), it keeps its
// drain-proof listener open before exiting -- a deliberate, bounded, purely
// passive window for a replacement process to still ask it for the
// already-decided answer. It does not retry, re-check, or act on anything;
// it only keeps answering with what it already knows. A test may shrink
// this via the package var below.
var drainProofGrace = 5 * time.Second

// DrainProofStatus is the one-word outcome of a drain-proof query. Only
// DrainProofDrained is positive evidence of anything; every other value
// means the caller has no proof either way and must not treat it as either
// a confirmed drain or a confirmed survivor.
type DrainProofStatus string

const (
	// DrainProofDrained is the helper's own authoritative confirmation,
	// for the exact attempt and agent named in the request, that
	// killAndConfirmAgent reported a nil CleanupErr -- never a weaker
	// check. On Linux that already includes reapAdoptedDescendants: a
	// descendant that called setsid(2) and was adopted by this helper's
	// subreaper status is confirmed gone too, not just the signalled
	// process group. On Darwin, which has no subreaper equivalent, it
	// covers the process group only -- see the package doc and
	// RequestDrainProof for that platform's pinned limitation.
	DrainProofDrained DrainProofStatus = "drained"
	// DrainProofPending means this is the right attempt and helper, but
	// its lifecycle has not concluded yet (or the agent identity is not
	// known yet). Ask again later; it is never proof of anything.
	DrainProofPending DrainProofStatus = "pending"
	// DrainProofUncertain means the lifecycle concluded but cleanup
	// itself could not confirm the group empty (a non-nil CleanupErr).
	// This is explicitly not a survivor proof either -- only that no
	// positive evidence of either outcome exists.
	DrainProofUncertain DrainProofStatus = "uncertain"
	// DrainProofMismatch means the request's identity does not match
	// this helper's own -- a malformed request, the wrong attempt, or a
	// query that arrived before any agent identity is known and so
	// cannot yet be matched. Never treated as proof of anything.
	DrainProofMismatch DrainProofStatus = "mismatch"
)

// DrainProofRequest names the exact launch attempt and agent a caller wants
// proof about. Every field must match this helper's own values exactly;
// there is no partial or best-effort match. A caller obtains these values
// from the trusted, out-of-band record it kept before it could have lost
// the original LaunchHandle -- see RequestDrainProof's integration contract.
type DrainProofRequest struct {
	HelperPID   int    `json:"helper_pid"`
	HelperStart int64  `json:"helper_start"`
	Generation  uint64 `json:"generation"`
	Nonce       string `json:"nonce"`
	AgentPID    int    `json:"agent_pid"`
}

// DrainProofReply is the helper's answer. Identity, HelperPID, HelperStart,
// Outcome and ExitAt are populated only when Status is DrainProofDrained.
type DrainProofReply struct {
	Status      DrainProofStatus `json:"status"`
	Identity    Identity         `json:"identity,omitempty"`
	HelperPID   int              `json:"helper_pid,omitempty"`
	HelperStart int64            `json:"helper_start,omitempty"`
	Outcome     string           `json:"outcome,omitempty"`
	ExitAt      time.Time        `json:"exit_at,omitempty"`
}

// drainProofServer is this helper's own, in-memory, passive record of the
// one attempt and agent it is responsible for. Every exported-looking
// method is nil-receiver safe, since a non-fenced Launch (or a fenced one
// whose listener failed to start) never creates one and must not need a
// nil check at every call site.
type drainProofServer struct {
	mu sync.Mutex

	helperPID   int
	helperStart int64
	generation  uint64
	nonce       string

	agentKnown bool
	agentPID   int
	agentStart int64
	groupID    int

	concluded bool
	drained   bool
	outcome   string
	exitAt    time.Time
}

func (s *drainProofServer) setAgent(id Identity) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agentPID, s.agentStart, s.groupID, s.agentKnown = id.PID, id.StartTime, id.GroupID, true
}

// conclude records this helper's one, final, authoritative cleanup
// outcome. drained must be exactly cleanupErr == nil from
// killAndConfirmAgent (which, on Linux, already folds in
// reapAdoptedDescendants) -- never a weaker signal such as a writable
// "complete" claim, a missing PID, or a closed pipe.
func (s *drainProofServer) conclude(outcome string, exitAt time.Time, drained bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.outcome, s.exitAt, s.drained, s.concluded = outcome, exitAt, drained, true
}

func (s *drainProofServer) handle(req DrainProofRequest) DrainProofReply {
	s.mu.Lock()
	defer s.mu.Unlock()
	if req.AgentPID == 0 || req.HelperPID != s.helperPID || req.HelperStart != s.helperStart ||
		req.Generation != s.generation || req.Nonce != s.nonce {
		return DrainProofReply{Status: DrainProofMismatch}
	}
	if !s.agentKnown {
		return DrainProofReply{Status: DrainProofPending}
	}
	if req.AgentPID != s.agentPID {
		return DrainProofReply{Status: DrainProofMismatch}
	}
	if !s.concluded {
		return DrainProofReply{Status: DrainProofPending}
	}
	if !s.drained {
		return DrainProofReply{Status: DrainProofUncertain}
	}
	return DrainProofReply{
		Status:      DrainProofDrained,
		Identity:    Identity{PID: s.agentPID, StartTime: s.agentStart, GroupID: s.groupID},
		HelperPID:   s.helperPID,
		HelperStart: s.helperStart,
		Outcome:     s.outcome,
		ExitAt:      s.exitAt,
	}
}

func (s *drainProofServer) serve(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go s.serveConn(conn)
	}
}

func (s *drainProofServer) serveConn(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(time.Now().Add(drainProofIOTimeout))
	var req DrainProofRequest
	if err := json.NewDecoder(io.LimitReader(conn, 4096)).Decode(&req); err != nil {
		_ = json.NewEncoder(conn).Encode(DrainProofReply{Status: DrainProofMismatch})
		return
	}
	_ = json.NewEncoder(conn).Encode(s.handle(req))
}

// startDrainProofServer opens this helper's drain-proof listener inside a
// fenced attempt's own directory and returns the server to update as the
// lifecycle progresses, plus a stop func that closes and removes it. For a
// non-fenced launch (fencedDir == ""), or when the listener itself cannot
// be opened (e.g. a path too long for AF_UNIX), it returns a nil server and
// a no-op stop: the launch proceeds exactly as before, only without the
// ability to answer drain-proof queries -- never a reason to fail the
// launch itself, and never a reason for a query to see anything but a
// connection failure, which callers must already treat as no-proof.
func startDrainProofServer(fencedDir string, permit ownership.Record) (*drainProofServer, func()) {
	noop := func() {}
	if fencedDir == "" {
		return nil, noop
	}
	path := filepath.Join(fencedDir, drainProofSocketName)
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, noop
	}
	_ = os.Chmod(path, 0o600)
	srv := &drainProofServer{
		helperPID:   permit.HelperPID,
		helperStart: permit.HelperStart,
		generation:  permit.Generation,
		nonce:       permit.Nonce,
	}
	go srv.serve(ln)
	return srv, func() {
		_ = ln.Close()
		_ = os.Remove(path)
	}
}

// RequestDrainProof is the API a replacement process -- one that lost the
// original LaunchHandle and every pipe it owned -- uses to ask the still
// (or still-briefly) running helper itself, directly, for authoritative
// proof that it finished draining one exact launch attempt's agent and
// process group. It never reads or depends on anything the original
// caller held; the only input is fencedDir (the same directory
// LaunchFenced was given) and req, naming the exact attempt and agent.
//
// Integration contract: the caller must already hold, from a source this
// package neither writes nor reads, every field of req for the exact
// attempt it means to ask about. In this codebase that source is the
// ownership package's own persisted Record for fencedDir -- Generation,
// Nonce, HelperPID and HelperStart are set before launch, and AgentPID is
// set (durably, before this helper ever reports "ready") by
// ownership.Launch. Reading that record is this function's caller's job,
// not this package's: procs neither imports the ownership *reader* path
// here nor assumes any particular persistence mechanism beyond the
// listener this file opens inside the same directory.
//
// A non-nil error means no connection could be made at all -- most often
// because the helper has already exited, whether cleanly after its own
// drainProofGrace window or because it never reached a fenced launch in
// the first place. That is never proof of a survivor: callers must treat
// it exactly like DrainProofPending, DrainProofUncertain or
// DrainProofMismatch -- as "no proof available," falling back to
// independent reconciliation (see ownership.Recover) rather than assuming
// either outcome.
//
// A reply of DrainProofDrained carries exactly killAndConfirmAgent's own
// nil-CleanupErr guarantee for this exact attempt and agent -- on Linux
// that already covers a descendant that called setsid(2) and was adopted
// by this helper's subreaper status (see reapAdoptedDescendants); on
// Darwin, which has no subreaper equivalent, it covers only the signalled
// process group, the same pinned, documented limitation the package doc
// describes for Start/Stop/StopIdentity. This function never strengthens
// that guarantee and never weakens it either. It also grants no
// permission to signal anything -- it is read-only observation, nothing
// more.
func RequestDrainProof(ctx context.Context, fencedDir string, req DrainProofRequest) (DrainProofReply, error) {
	dialCtx, cancel := context.WithTimeout(ctx, waitLimit)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(dialCtx, "unix", filepath.Join(fencedDir, drainProofSocketName))
	if err != nil {
		return DrainProofReply{}, fmt.Errorf("procs: drain proof dial: %w", err)
	}
	defer func() { _ = conn.Close() }()
	deadline := time.Now().Add(waitLimit)
	if d, ok := dialCtx.Deadline(); ok {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return DrainProofReply{}, fmt.Errorf("procs: drain proof request: %w", err)
	}
	if cw, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
	var reply DrainProofReply
	if err := json.NewDecoder(io.LimitReader(conn, 4096)).Decode(&reply); err != nil {
		return DrainProofReply{}, fmt.Errorf("procs: drain proof response: %w", err)
	}
	return reply, nil
}
