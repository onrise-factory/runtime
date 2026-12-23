//go:build linux || darwin

package ownership

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"github.com/onrise-factory/runtime/internal/drainpeer"
)

// Decision is a replay gate, not a cleanup certificate. Reconcile means
// preserve the record and seek independent proof before any replay or signal.
type Decision uint8

// ErrReconciliationRequired means cleanup has not been independently proved.
// The caller must retain the attempt and obtain trustworthy cleanup evidence.
var ErrReconciliationRequired = errors.New("ownership: reconciliation required before replay")

const (
	Reconcile Decision = iota
	FencedDecision
)

// Reserve records intent before the trusted helper reaches its launch point.
// The caller supplies a unique generation and unpredictable nonce for this
// attempt. A record whose launch ever crossed authorization -- Launching,
// running or complete -- is never silently replaced: begin's own ENOENT
// requirement still refuses those. The one exception is a record this same
// directory's Recover already fenced (Decision FencedDecision, Phase
// Fenced): that phase is itself the durable, independently-written proof
// that the retried stage never ran, so a fresh reservation may supersede
// it -- never by deleting the old record, only by atomically overwriting it
// with the new one, same as every other write here.
func Reserve(ctx context.Context, dir string, r Record) error {
	l, err := Acquire(ctx, dir)
	if err != nil {
		return err
	}
	defer func() { _ = l.Close() }()
	r.Phase = Reserved
	existing, readErr := l.Read()
	if readErr != nil {
		if !errors.Is(readErr, unix.ENOENT) {
			return readErr
		}
		return l.begin(r)
	}
	if existing.Phase != Fenced {
		return ErrTransition
	}
	if !valid(r) || r.Attempt != filepath.Base(l.dir) {
		return ErrTransition
	}
	return l.write(r)
}

// Launch is the only authorization path for a reserved attempt. The stable
// lock spans the durable launch transition, spawn callback and registration.
// If the callback or registration fails, launching evidence remains and
// recovery must reconcile. Callers must retain the spawned child's handle.
func Launch(ctx context.Context, dir string, permit Record, spawn func() (int, error)) error {
	l, err := Acquire(ctx, dir)
	if err != nil {
		return err
	}
	defer func() { _ = l.Close() }()
	r, err := l.Read()
	if err != nil {
		return err
	}
	if r.Phase != Reserved || !sameLaunch(r, permit) {
		return ErrTransition
	}
	r.Phase = Launching
	if err := l.write(r); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	pid, err := spawn()
	if err != nil {
		return err
	}
	if pid <= 0 {
		return fmt.Errorf("ownership: invalid spawned PID")
	}
	r.AgentPID = pid
	return l.Running(r)
}

// Recover fences only an attempt that never crossed launch authorization.
// A missing, malformed, launching, running or complete record cannot prove
// cleanup. Lock contention returns Reconcile with the bounded acquire error.
func Recover(ctx context.Context, dir string) (Decision, error) {
	l, err := Acquire(ctx, dir)
	if err != nil {
		return Reconcile, err
	}
	defer func() { _ = l.Close() }()
	r, err := l.Read()
	if err != nil {
		return Reconcile, fmt.Errorf("%w: inspect retained evidence for %q: %w", ErrReconciliationRequired, dir, err)
	}
	if r.Phase == Fenced {
		return FencedDecision, nil
	}
	if r.Phase != Reserved {
		return Reconcile, fmt.Errorf("%w: attempt %q is %s; verify helper cleanup and descendants before replay", ErrReconciliationRequired, r.Attempt, r.Phase)
	}
	r.Phase = Fenced
	if err := l.write(r); err != nil {
		return Reconcile, err
	}
	return FencedDecision, nil
}

// RecoverAuthorized reports the record Recover refused to fence for
// crossing authorization: evidence for dialing the live helper.
// Returns ErrTransition for any phase Recover already handles itself.
// The Record alone is never evidence of drainage -- see FenceDrained.
func RecoverAuthorized(ctx context.Context, dir string) (Record, error) {
	l, err := Acquire(ctx, dir)
	if err != nil {
		return Record{}, err
	}
	defer func() { _ = l.Close() }()
	r, err := l.Read()
	if err != nil {
		return Record{}, err
	}
	if r.Phase != Launching && r.Phase != RunningPhase && r.Phase != Complete {
		return Record{}, ErrTransition
	}
	return r, nil
}

// drainReplyStatus is the one value a wire reply's "status" key reports
// genuine drainage with; it mirrors procs.DrainProofDrained's literal
// wire string, never imported (ownership cannot import procs).
const drainReplyStatus = "drained"

// drainReply is the minimal shape FenceDrained itself decodes off conn;
// matched by JSON field name alone against procs.DrainProofReply's wire
// format, with no shared Go type and no other field ownership needs.
type drainReply struct {
	Status      string `json:"status"`
	HelperPID   int    `json:"helper_pid"`
	HelperStart int64  `json:"helper_start"`
	Identity    struct {
		PID int `json:"pid"`
	} `json:"identity"`
}

// fenceDrainedDialTimeout bounds FenceDrained's own dial and kernel
// peer-identity check, performed by drainpeer.DialVerified.
const fenceDrainedDialTimeout = 5 * time.Second

// fenceDrainedIOTimeout bounds FenceDrained's own request write and
// reply read, once drainpeer.DialVerified has returned a connection
// whose peer it has already confirmed, by the kernel alone, is this
// exact identity's own helper.
const fenceDrainedIOTimeout = 2 * time.Second

// afterFenceDrainedReply runs, if set, right after FenceDrained decodes
// its own reply and before its final ctx.Err() check -- a test-only
// hook to cancel ctx at exactly that point deterministically.
var afterFenceDrainedReply func()

// FenceDrained durably fences a crossed-authorization record, never on
// a caller's say-so: it builds the request itself from this record's
// own freshly re-read identity, dials and kernel-peer-verifies the live
// helper that identity names itself (drainpeer.DialVerified -- not a
// connection or any other evidence a caller supplies: a caller cannot
// assert this; it requires actually being that exact (PID, start time)
// process), sends the request over that connection, and decodes its
// raw reply itself. No Record field, however obtained (RecoverAuthorized
// or a plain Acquire+Read), is ever treated as proof: only a live reply,
// read here, naming this exact identity as genuinely drained, is. Even
// an already-fenced row is re-verified the same way first, so a stale
// identity a fresh Reserve has already superseded can never be mistaken
// for this record's own current success. ctx is checked again
// immediately before reporting FencedDecision at all -- on the
// already-Fenced shortcut exactly as on the one write that first sets
// it: cancellation there, including between the reply's decode and
// this decision, reports Reconcile, never a replay-eligible fence.
func FenceDrained(ctx context.Context, dir string) (Decision, error) {
	l, err := Acquire(ctx, dir)
	if err != nil {
		return Reconcile, err
	}
	defer func() { _ = l.Close() }()
	r, err := l.Read()
	if err != nil {
		return Reconcile, fmt.Errorf("%w: re-inspect retained evidence for %q: %w", ErrReconciliationRequired, dir, err)
	}
	if r.Phase != RunningPhase && r.Phase != Complete && r.Phase != Fenced {
		return Reconcile, ErrTransition
	}
	dialCtx, dialCancel := context.WithTimeout(ctx, fenceDrainedDialTimeout)
	addr := drainpeer.DialAddr(dir, r.Generation, r.Nonce, r.HelperPID, r.HelperStart)
	conn, err := drainpeer.DialVerified(dialCtx, addr, r.HelperPID, r.HelperStart)
	dialCancel()
	if err != nil {
		return Reconcile, fmt.Errorf("%w: %v", ErrTransition, err)
	}
	defer func() { _ = conn.Close() }()
	deadline := time.Now().Add(fenceDrainedIOTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	_ = conn.SetDeadline(deadline)
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			_ = conn.Close()
		case <-done:
		}
	}()
	req := struct {
		HelperPID   int    `json:"helper_pid"`
		HelperStart int64  `json:"helper_start"`
		Generation  uint64 `json:"generation"`
		Nonce       string `json:"nonce"`
		AgentPID    int    `json:"agent_pid"`
	}{r.HelperPID, r.HelperStart, r.Generation, r.Nonce, r.AgentPID}
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return Reconcile, fmt.Errorf("ownership: drain proof request: %w", err)
	}
	var reply drainReply
	if err := json.NewDecoder(io.LimitReader(conn, 4096)).Decode(&reply); err != nil {
		return Reconcile, fmt.Errorf("ownership: drain proof reply: %w", err)
	}
	if afterFenceDrainedReply != nil {
		afterFenceDrainedReply()
	}
	verified := reply.Status == drainReplyStatus && reply.HelperPID == r.HelperPID &&
		reply.HelperStart == r.HelperStart && reply.Identity.PID == r.AgentPID
	if !verified {
		return Reconcile, ErrTransition
	}
	if err := ctx.Err(); err != nil {
		return Reconcile, err
	}
	if r.Phase == Fenced {
		return FencedDecision, nil
	}
	r.Phase = Fenced
	if err := l.write(r); err != nil {
		return Reconcile, err
	}
	return FencedDecision, nil
}
