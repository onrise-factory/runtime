//go:build linux || darwin

package procs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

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

// drainProofAddrHash derives a short, fixed-length socket name from one
// attempt's own identity, never from fencedDir's length, so an ordinary
// (long or deep) attempt directory can never push a real address past
// AF_UNIX's limit. Server and client compute it identically, no extra IPC.
func drainProofAddrHash(fencedDir string, generation uint64, nonce string, helperPID int, helperStart int64) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%s\x00%d\x00%d", fencedDir, generation, nonce, helperPID, helperStart)))
	return hex.EncodeToString(h[:12])
}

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
func RequestDrainProof(ctx context.Context, fencedDir string, req DrainProofRequest) (DrainProofReply, error) {
	dialCtx, cancel := context.WithTimeout(ctx, waitLimit)
	defer cancel()
	var d net.Dialer
	rawConn, err := d.DialContext(dialCtx, "unix", drainProofDialAddr(fencedDir, req))
	if err != nil {
		return DrainProofReply{}, fmt.Errorf("procs: drain proof dial: %w", err)
	}
	conn := rawConn.(*net.UnixConn)
	defer func() { _ = conn.Close() }()

	pid, err := peerPID(conn)
	if err != nil {
		return DrainProofReply{}, fmt.Errorf("procs: drain proof peer identity: %w", err)
	}
	peerStart, err := readStartTime(pid)
	if err != nil || pid != req.HelperPID || peerStart != req.HelperStart {
		return DrainProofReply{}, ErrDrainProofPeerUnverified
	}

	// Bounds the write/read below on ctx itself, not just dialCtx's fixed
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
	if d, ok := dialCtx.Deadline(); ok {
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

// VerifyLaunchReplaySafe is ownership.Recover, extended with this
// package's own independent drain proof for exactly the one gap
// ownership.Recover documents and refuses to close itself: a launch
// record that crossed authorization (Launching, running or complete).
// ownership.Recover alone already correctly fences everything else
// (missing, malformed, Reserved or already-Fenced evidence); this
// function changes nothing about that and defers to it first. Only
// when Recover itself reports ErrReconciliationRequired does this seek
// RequestDrainProof, and only for a record that already names a known
// agent PID (RecoverAuthorized's own requirement) -- a crossed-phase
// record with no agent PID yet (a crash between spawn and its PID
// being durably written) has no identity to query the helper about,
// and stays exactly as unsafe as it always has (the K2 I5 gap,
// unaffected by this function).
//
// This is the single decision both internal/engine.Engine.Recover and
// internal/pipeline.Pipeline.Recover use (wired through each package's
// own injection point, never duplicated), so their replay-safety
// verdicts for identical launch evidence can never diverge. It never
// signals a process, never resets a worktree, and never trusts a raw
// PID or an in-band "complete" claim -- only RequestDrainProof's own
// kernel-verified, helper-confirmed DrainProofDrained reply, checked
// again here against the exact record it was requested for before
// ownership.FenceDrained is ever asked to durably apply it. Any
// failure along this path -- dial, peer mismatch, pending, uncertain,
// mismatch, or ctx cancellation -- is reported back as Reconcile with
// Recover's own original error, never a fatal one: the caller's
// response to "not proven" is to park the attempt at needs_reconcile,
// not to treat an inconclusive query as either a confirmed drain or a
// confirmed survivor.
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
	reply, derr := RequestDrainProof(ctx, dir, DrainProofRequest{
		HelperPID:   record.HelperPID,
		HelperStart: record.HelperStart,
		Generation:  record.Generation,
		Nonce:       record.Nonce,
		AgentPID:    record.AgentPID,
	})
	if derr != nil || reply.Status != DrainProofDrained {
		return ownership.Reconcile, err
	}
	return ownership.FenceDrained(ctx, dir, record)
}
