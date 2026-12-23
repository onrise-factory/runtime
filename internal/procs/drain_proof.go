//go:build linux || darwin

package procs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/onrise-factory/runtime/internal/drainpeer"
	"github.com/onrise-factory/runtime/internal/ownership"
)

// drainProofIOTimeout bounds a single query's read/write.
const drainProofIOTimeout = 2 * time.Second

// drainProofGrace is how much longer, after this helper's lifecycle has
// concluded, it keeps its drain-proof listener open -- a bounded, purely
// passive window to answer the already-decided outcome. It never retries
// or re-checks anything.
var drainProofGrace = 5 * time.Second

// afterDrainProofDecode runs, if set, right after RequestDrainProof decodes
// a reply and before its final ctx.Err() check -- a test-only hook to
// cancel ctx at exactly that point deterministically.
var afterDrainProofDecode func()

// DrainProofStatus is the one-word outcome of a drain-proof query. Only
// DrainProofDrained is positive evidence of anything; every other value
// means the caller has no proof either way and must not treat it as either
// a confirmed drain or a confirmed survivor.
type DrainProofStatus string

const (
	// DrainProofDrained: killAndConfirmAgent reported a nil CleanupErr --
	// on Linux including reapAdoptedDescendants; gated off by
	// fullCoverage on Darwin. See RequestDrainProof.
	DrainProofDrained DrainProofStatus = "drained"
	// DrainProofPending: lifecycle not concluded yet.
	DrainProofPending DrainProofStatus = "pending"
	// DrainProofUncertain: concluded but not drained, or
	// fullCoverage/registration disqualifies it.
	DrainProofUncertain DrainProofStatus = "uncertain"
	// DrainProofMismatch: the request's identity does not match.
	DrainProofMismatch DrainProofStatus = "mismatch"
)

// DrainProofRequest names the exact launch attempt and agent a caller
// wants proof about; see RequestDrainProof's integration contract.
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
// one attempt and agent it is responsible for. Every method is
// nil-receiver safe, since a non-fenced (or listener-failed) launch never
// creates one.
type drainProofServer struct {
	mu sync.Mutex

	helperPID   int
	helperStart int64
	generation  uint64
	nonce       string

	// fullCoverage is drainProofFullCoverage read in the original
	// (pre-re-exec) process and threaded in via launchRequest -- never
	// the bare package var directly, which inside this re-exec'd child
	// is always the platform's compiled default. See startDrainProofServer.
	fullCoverage bool

	agentKnown         bool
	agentPID           int
	agentStart         int64
	groupID            int
	registrationFailed bool

	concluded bool
	drained   bool
	outcome   string
	exitAt    time.Time
}

// setAgent records the agent this helper is responsible for.
// registrationFailed, true whenever ownership.Launch could not durably
// register this agent despite a successful spawn, never skips the real
// cleanup below -- only handle's later DrainProofDrained claim.
func (s *drainProofServer) setAgent(id Identity, registrationFailed bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agentPID, s.agentStart, s.groupID, s.agentKnown, s.registrationFailed = id.PID, id.StartTime, id.GroupID, true, registrationFailed
}

// conclude records this helper's final cleanup outcome. drained must be
// exactly cleanupErr == nil from killAndConfirmAgent, never a weaker
// signal such as a writable "complete" claim or a closed pipe.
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
	if !s.drained || s.registrationFailed || !s.fullCoverage {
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

// startDrainProofServer opens this helper's drain-proof listener (see
// openDrainProofListener), or returns a nil server and a no-op stop for
// a non-fenced launch or a rare listener-open failure: never a reason to
// fail the launch, and a query there sees only a connection failure.
func startDrainProofServer(fencedDir string, permit ownership.Record, fullCoverage bool) (*drainProofServer, func()) {
	noop := func() {}
	if fencedDir == "" {
		return nil, noop
	}
	ln, cleanup, err := openDrainProofListener(fencedDir, permit)
	if err != nil {
		return nil, noop
	}
	srv := &drainProofServer{
		helperPID:    permit.HelperPID,
		helperStart:  permit.HelperStart,
		generation:   permit.Generation,
		nonce:        permit.Nonce,
		fullCoverage: fullCoverage,
	}
	go srv.serve(ln)
	return srv, cleanup
}

// ErrDrainProofPeerUnverified means the live process answering is not,
// by the kernel's own peer-identity check (see peerPID), the exact
// helper incarnation req names. Fires before this ever sends req's
// Nonce or Generation; treat like a dial failure: no proof either way.
var ErrDrainProofPeerUnverified = fmt.Errorf("procs: drain proof peer is not the named helper incarnation")

// RequestDrainProof is the API a replacement process -- one that lost
// the original LaunchHandle and every pipe it owned -- uses to ask the
// still (or still-briefly) running helper directly for authoritative
// proof it finished draining one exact launch attempt's agent and group.
//
// Integration contract: the caller must already hold, from a trusted
// source this package neither writes nor reads, every field of req. In
// this codebase that source is ownership's own persisted Record:
// Generation, Nonce, HelperPID, HelperStart set before launch, AgentPID
// durably by ownership.Launch -- itself only a writable claim, never
// cleanup evidence. This function proves or disproves it by connecting
// to the live helper the record names and verifying, via the kernel
// (peerPID), that it is still that exact incarnation -- not a reused
// PID, not an unrelated process on the same address -- before ever
// sending the Nonce or Generation, and before ever trusting the reply.
//
// A non-nil error means no verified proof exists either way: treat it
// like DrainProofPending/Uncertain/Mismatch and fall back to independent
// reconciliation (see ownership.Recover).
//
// DrainProofDrained carries killAndConfirmAgent's nil-CleanupErr
// guarantee, gated by drainProofFullCoverage so it is only ever reported
// where that already covers a setsid(2) descendant (Linux only); on
// Darwin this never reports DrainProofDrained -- the same pinned
// limitation Start/Stop/StopIdentity have. Read-only observation, no
// signal permission.
// dialVerifiedHelper dials fencedDir's live helper and verifies, via the
// kernel (peerPID), that the connected peer is still the exact
// incarnation req names -- not a reused PID, not an unrelated process on
// the same address -- before anything is ever sent or trusted. The dial
// and the peer check both live in drainpeer, not here, so this and
// ownership.FenceDrained's own dial can never compute a different
// address or disagree about what "verified" means.
func dialVerifiedHelper(ctx context.Context, fencedDir string, req DrainProofRequest) (*net.UnixConn, error) {
	dialCtx, cancel := context.WithTimeout(ctx, waitLimit)
	defer cancel()
	addr := drainpeer.DialAddr(fencedDir, req.Generation, req.Nonce, req.HelperPID, req.HelperStart)
	conn, err := drainpeer.DialVerified(dialCtx, addr, req.HelperPID, req.HelperStart)
	if err != nil {
		if errors.Is(err, drainpeer.ErrPeerUnverified) {
			return nil, ErrDrainProofPeerUnverified
		}
		return nil, fmt.Errorf("procs: drain proof dial: %w", err)
	}
	return conn, nil
}

func RequestDrainProof(ctx context.Context, fencedDir string, req DrainProofRequest) (DrainProofReply, error) {
	conn, err := dialVerifiedHelper(ctx, fencedDir, req)
	if err != nil {
		return DrainProofReply{}, err
	}
	defer func() { _ = conn.Close() }()

	// Bounds the write/read below on ctx itself, not just a fixed
	// deadline: cancellation mid-exchange closes conn immediately.
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()

	deadline := time.Now().Add(waitLimit)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return DrainProofReply{}, fmt.Errorf("procs: drain proof request: %w", err)
	}
	_ = conn.CloseWrite()
	var reply DrainProofReply
	if err := json.NewDecoder(io.LimitReader(conn, 4096)).Decode(&reply); err != nil {
		return DrainProofReply{}, fmt.Errorf("procs: drain proof response: %w", err)
	}
	if afterDrainProofDecode != nil {
		afterDrainProofDecode()
	}
	// Fail closed even on an already-decoded reply once ctx is done.
	if err := ctx.Err(); err != nil {
		return DrainProofReply{}, fmt.Errorf("procs: drain proof: %w", err)
	}
	if reply.Status == DrainProofDrained && (reply.HelperPID != req.HelperPID || reply.HelperStart != req.HelperStart || reply.Identity.PID != req.AgentPID) {
		return DrainProofReply{}, fmt.Errorf("procs: drain proof: affirmative reply does not name the requested attempt")
	}
	return reply, nil
}

// VerifyLaunchReplaySafe is ownership.Recover, extended with drain
// proof for a record that crossed authorization: only seeks
// RequestDrainProof when Recover reports ErrReconciliationRequired for
// a record with a known agent PID. Both internal/engine.Engine.Recover
// and internal/pipeline.Pipeline.Recover use this one function.
func VerifyLaunchReplaySafe(ctx context.Context, dir string) (ownership.Decision, error) {
	decision, err := ownership.Recover(ctx, dir)
	if err == nil {
		return decision, nil
	}
	if !errors.Is(err, ownership.ErrReconciliationRequired) {
		return ownership.Reconcile, err
	}
	record, rerr := ownership.RecoverAuthorized(ctx, dir)
	if rerr != nil || record.AgentPID <= 0 {
		return ownership.Reconcile, err
	}
	// ownership.FenceDrained dials and verifies the live helper itself
	// (see drainpeer), in one round trip, and fences only on a reply it
	// decodes and checks itself: nothing this package hands it is ever
	// trusted in place of that. Its own dial/transport error is not the
	// caller-facing one on failure: Recover's ErrReconciliationRequired
	// is, exactly as when no drain proof was sought at all, so a
	// retried Recover is told to keep seeking proof, not given a
	// transient dial error to misinterpret.
	if decision, ferr := ownership.FenceDrained(ctx, dir); ferr == nil {
		return decision, nil
	}
	return ownership.Reconcile, err
}
