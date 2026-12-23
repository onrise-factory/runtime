package ownership

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/drainpeer"
)

func attempt() Record {
	return Record{Attempt: "a", Generation: 7, Nonce: "launch-token", HelperPID: os.Getpid(), HelperStart: 12345}
}

func attemptDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "a")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// shortSocketDir is attemptDir's counterpart for the tests that bind a real
// drain-proof unix listener (serveGenuineHelper's callers): it anchors the
// attempt directory under a fixed, short root ("/tmp" directly, never
// os.TempDir()/$TMPDIR) so the socket path drainpeer_darwin.go's DialAddr
// derives from it stays well under sockaddr_un.sun_path's limit regardless
// of how long the ambient TMPDIR is -- see
// TestFenceDrainedSocketFixtureBindsUnderLongTMPDIR and Factory #100 job
// 158224393330.
func shortSocketDir(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "ofd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	dir := filepath.Join(root, "a")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestFenceDrainedSocketFixtureBindsUnderLongTMPDIR proves the drain-proof
// listener fixture the four TestFenceDrained_* tests share keeps working no
// matter how long the ambient TMPDIR is. Those tests bind a real unix
// listener at a path derived from their attempt directory
// (drainpeer_darwin.go's DialAddr joins it with "procs-drain.sock"), and
// Factory #100 job 158224393330 failed on macOS CI binding
// .../TestFenceDrained_GenuineHelperReplyFences1353962658/001/a/procs-drain.sock:
// invalid argument, because sockaddr_un.sun_path is a fixed 104-byte buffer
// there (108 on Linux) and t.TempDir() rooted under a long TMPDIR plus the
// test's own name routinely overflows it. The failure mode is not
// Darwin-specific -- it is any AF_UNIX filesystem path exceeding sun_path --
// so it reproduces here on Linux by forcing TMPDIR long and binding the same
// "procs-drain.sock" join directly, without needing drainpeer.DialAddr
// itself (which on Linux already sidesteps this via the abstract namespace,
// masking the bug for anything that isn't exactly this filesystem-path
// formula).
func TestFenceDrainedSocketFixtureBindsUnderLongTMPDIR(t *testing.T) {
	// t.TempDir() caches its base directory on first use, so the long root
	// must come from a plain os.MkdirTemp, not t.TempDir(): calling the
	// latter before t.Setenv would lock in the short default root before
	// TMPDIR ever takes effect, leaving every later t.TempDir() call (what
	// attemptDir and shortSocketDir rely on) rooted under it regardless.
	base, err := os.MkdirTemp("", "long-tmpdir-repro")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	longRoot := filepath.Join(base, strings.Repeat("x", 80))
	if err := os.MkdirAll(longRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", longRoot)

	oldDir := attemptDir(t)
	oldAddr := filepath.Join(oldDir, "procs-drain.sock")
	if len(oldAddr) <= 108 {
		t.Fatalf("test setup did not produce a long enough path to reproduce the bug: %d bytes: %s", len(oldAddr), oldAddr)
	}
	if ln, err := net.Listen("unix", oldAddr); err == nil {
		_ = ln.Close()
		t.Fatalf("expected the long-TMPDIR-rooted fixture path to fail to bind (reproducing the sun_path-overflow class of failure), got no error for %q (%d bytes)", oldAddr, len(oldAddr))
	}

	newDir := shortSocketDir(t)
	newAddr := filepath.Join(newDir, "procs-drain.sock")
	ln, err := net.Listen("unix", newAddr)
	if err != nil {
		t.Fatalf("shortSocketDir still produced an unbindable path under a long TMPDIR: %q (%d bytes): %v", newAddr, len(newAddr), err)
	}
	_ = ln.Close()
}

func TestRecoveryFencesDelayedInterprocessLaunch(t *testing.T) {
	dir := attemptDir(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestCoordinationActor$") //nolint:gosec // rerun this test binary
	cmd.Env = append(os.Environ(), "OWNERSHIP_ACTOR=delayed", "OWNERSHIP_DIR="+dir)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || line != "reserved\n" {
		t.Fatalf("actor: %q %v", line, err)
	}
	decision, err := Recover(context.Background(), dir)
	if err != nil || decision != FencedDecision {
		t.Fatalf("recovery: %v %v", decision, err)
	}
	if _, err := in.Write([]byte("continue\n")); err != nil {
		t.Fatal(err)
	}
	line, err = bufio.NewReader(out).ReadString('\n')
	if err != nil || line != "fenced\n" {
		t.Fatalf("late launch: %q %v", line, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "spawned")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stale spawn marker: %v", err)
	}
	decision, err = Recover(context.Background(), dir)
	if err != nil || decision != FencedDecision {
		t.Fatalf("reopen recovery: %v %v", decision, err)
	}
	if err := Launch(context.Background(), dir, attempt(), func() (int, error) { t.Fatal("stale callback invoked"); return 0, nil }); !errors.Is(err, ErrTransition) {
		t.Fatalf("resurrected: %v", err)
	}
}

// TestReserve_SupersedesFencedRecord_AllowsRetry proves the replay-lifecycle
// fix: a stage whose first launch was Reserved and never crossed
// authorization, once Recover has durably fenced it, can be retried at the
// same deterministic LaunchDir -- reproducing the real K2/K3 proof harness
// failure (host: fenced startup failed: ownership: reserve: ownership:
// invalid state transition) that a blind second Reserve used to hit.
func TestReserve_SupersedesFencedRecord_AllowsRetry(t *testing.T) {
	dir := attemptDir(t)
	if err := Reserve(context.Background(), dir, attempt()); err != nil {
		t.Fatal(err)
	}
	decision, err := Recover(context.Background(), dir)
	if err != nil || decision != FencedDecision {
		t.Fatalf("recover: %v %v", decision, err)
	}
	retry := attempt()
	retry.Nonce = "retry-token"
	if err := Reserve(context.Background(), dir, retry); err != nil {
		t.Fatalf("retry reserve: %v", err)
	}
	lock, err := Acquire(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	r, err := lock.Read()
	if err != nil || r.Phase != Reserved || r.Nonce != "retry-token" {
		t.Fatalf("retried record: %+v %v", r, err)
	}
}

// TestReserve_NeverSupersedesLiveRecord proves the other half: a record
// that crossed authorization (Launching or running) still refuses any
// second Reserve, exactly as before -- only a Fenced record, Recover's own
// durable proof that nothing ran, may ever be superseded.
func TestReserve_NeverSupersedesLiveRecord(t *testing.T) {
	dir := attemptDir(t)
	if err := Reserve(context.Background(), dir, attempt()); err != nil {
		t.Fatal(err)
	}
	if err := Launch(context.Background(), dir, attempt(), func() (int, error) { return 4242, nil }); err != nil {
		t.Fatal(err)
	}
	retry := attempt()
	retry.Nonce = "retry-token"
	if err := Reserve(context.Background(), dir, retry); !errors.Is(err, ErrTransition) {
		t.Fatalf("live record superseded: %v", err)
	}
}

func TestLauncherWinsRecoveryCannotOverwrite(t *testing.T) {
	dir := attemptDir(t)
	if err := Reserve(context.Background(), dir, attempt()); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- Launch(context.Background(), dir, attempt(), func() (int, error) { close(started); time.Sleep(90 * time.Millisecond); return 999, nil })
	}()
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if decision, err := Recover(ctx, dir); decision != Reconcile || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("busy recovery: %v %v", decision, err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	decision, err := Recover(context.Background(), dir)
	if !errors.Is(err, ErrReconciliationRequired) || decision != Reconcile {
		t.Fatalf("live recovery: %v %v", decision, err)
	}
	lock, err := Acquire(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	r, err := lock.Read()
	if err != nil || r.Phase != RunningPhase || r.AgentPID != 999 {
		t.Fatalf("state overwritten: %+v %v", r, err)
	}
}

func TestRecoveryRetainsUncertainEvidence(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(string) error
	}{
		{"missing", func(string) error { return nil }},
		{"malformed", func(d string) error { return os.WriteFile(filepath.Join(d, recordName), []byte("{"), 0o600) }},
		{"incomplete", func(d string) error {
			return os.WriteFile(filepath.Join(d, recordName), []byte(`{"attempt":"a","generation":7,"helper_pid":1,"helper_start":1,"phase":"fenced"}`), 0o600)
		}},
		{"mismatched", func(d string) error {
			return os.WriteFile(filepath.Join(d, recordName), []byte(`{"attempt":"other","generation":1,"nonce":"n","helper_pid":1,"helper_start":1,"phase":"reserved"}`), 0o600)
		}},
		{"untrusted-fenced-field", func(d string) error {
			return os.WriteFile(filepath.Join(d, recordName), []byte(`{"attempt":"a","generation":7,"nonce":"n","helper_pid":1,"helper_start":1,"phase":"fenced","trusted":true}`), 0o600)
		}},
		{"conflicting-fenced-phase", func(d string) error {
			return os.WriteFile(filepath.Join(d, recordName), []byte(`{"attempt":"a","generation":7,"nonce":"n","helper_pid":1,"helper_start":1,"phase":"running","phase":"fenced"}`), 0o600)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := attemptDir(t)
			if err := tc.setup(dir); err != nil {
				t.Fatal(err)
			}
			decision, err := Recover(context.Background(), dir)
			if decision != Reconcile || !errors.Is(err, ErrReconciliationRequired) {
				t.Fatalf("unsafe proof: %v %v", decision, err)
			}
			if tc.name != "missing" {
				b, e := os.ReadFile(filepath.Join(dir, recordName)) //nolint:gosec // fixed record path in TempDir
				if e != nil || len(b) == 0 {
					t.Fatalf("evidence lost: %v", e)
				}
			}
		})
	}
}

func TestRecoveryRequiresActionForUnprovenCleanup(t *testing.T) {
	for _, phase := range []string{Launching, RunningPhase, Complete} {
		t.Run(phase, func(t *testing.T) {
			dir := attemptDir(t)
			r := attempt()
			r.Phase = phase
			if phase != Launching {
				r.AgentPID = 999
			}
			lock, err := Acquire(context.Background(), dir)
			if err != nil {
				t.Fatal(err)
			}
			if err := lock.write(r); err != nil {
				t.Fatal(err)
			}
			_ = lock.Close()
			decision, err := Recover(context.Background(), dir)
			if decision != Reconcile || !errors.Is(err, ErrReconciliationRequired) || !strings.Contains(err.Error(), phase) {
				t.Fatalf("missing actionable reconciliation: %v %v", decision, err)
			}
			lock, err = Acquire(context.Background(), dir)
			if err != nil {
				t.Fatal(err)
			}
			retained, readErr := lock.Read()
			_ = lock.Close()
			if readErr != nil || retained != r {
				t.Fatalf("evidence changed: %+v %v", retained, readErr)
			}
		})
	}
}

func TestInterruptedLaunchWriteDoesNotAuthorizeDelayedSpawn(t *testing.T) {
	dir := attemptDir(t)
	r := attempt()
	if err := Reserve(context.Background(), dir, r); err != nil {
		t.Fatal(err)
	}
	// A partial temporary write never reaches the atomic record replacement.
	if err := os.WriteFile(filepath.Join(dir, ".ownership-interrupted"), []byte(`{"phase":"launching"`), 0o600); err != nil {
		t.Fatal(err)
	}
	decision, err := Recover(context.Background(), dir)
	if decision != FencedDecision || err != nil {
		t.Fatalf("interrupted transition: %v %v", decision, err)
	}
	called := false
	err = Launch(context.Background(), dir, r, func() (int, error) { called = true; return 999, nil })
	if called || !errors.Is(err, ErrTransition) {
		t.Fatalf("old launch authorized: called=%t err=%v", called, err)
	}
}

func TestRecoveryAcrossActorCrash(t *testing.T) {
	for _, mode := range []string{"before", "reserved", "registered", "launching"} {
		t.Run(mode, func(t *testing.T) {
			dir := attemptDir(t)
			cmd := exec.Command(os.Args[0], "-test.run=^TestCoordinationActor$") //nolint:gosec // rerun this test binary
			cmd.Env = append(os.Environ(), "OWNERSHIP_ACTOR="+mode, "OWNERSHIP_DIR="+dir)
			if output, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("actor: %v %s", err, output)
			}
			decision, err := Recover(context.Background(), dir)
			if mode == "reserved" {
				if decision != FencedDecision || err != nil {
					t.Fatalf("reserved: %v %v", decision, err)
				}
				if again, err := Recover(context.Background(), dir); again != FencedDecision || err != nil {
					t.Fatalf("idempotence: %v %v", again, err)
				}
			} else if decision != Reconcile || (mode == "before" && err == nil) || (mode != "before" && !errors.Is(err, ErrReconciliationRequired)) {
				t.Fatalf("crash recovery: %v %v", decision, err)
			}
			if mode != "before" {
				lock, err := Acquire(context.Background(), dir)
				if err != nil {
					t.Fatal(err)
				}
				r, err := lock.Read()
				_ = lock.Close()
				if err != nil {
					t.Fatalf("evidence lost: %v", err)
				}
				if mode == "registered" && (r.Phase != RunningPhase || r.AgentPID != 999) {
					t.Fatalf("registered lost: %+v", r)
				}
				if mode == "launching" && r.Phase != Launching {
					t.Fatalf("uncertain launch lost: %+v", r)
				}
			}
		})
	}
}

// drainWireReply mirrors procs.DrainProofReply's wire shape by field
// name only (ownership cannot import procs); serveGenuineHelper's
// scripted server side encodes it to drive FenceDrained's own
// dial/decode/verify logic end to end, over a real unix socket.
type drainWireReply struct {
	Status      string `json:"status"`
	HelperPID   int    `json:"helper_pid"`
	HelperStart int64  `json:"helper_start"`
	Identity    struct {
		PID int `json:"pid"`
	} `json:"identity"`
}

// realSelf sets r's HelperPID/HelperStart to this test process's own,
// kernel-verifiable identity, so a listener this same test binds at
// drainpeer.DialAddr(dir, r...) can genuinely pass FenceDrained's own
// peer check -- not a value a test merely asserts, but one the kernel
// itself will independently confirm when FenceDrained dials in.
func realSelf(t *testing.T, r *Record) {
	t.Helper()
	start, err := drainpeer.SelfStartTime()
	if err != nil {
		t.Fatal(err)
	}
	r.HelperPID, r.HelperStart = os.Getpid(), start
}

// serveGenuineHelper binds a real unix listener at the exact address
// drainpeer.DialAddr derives for r's identity and answers the one
// connection FenceDrained's own dial makes with reply. r's
// HelperPID/HelperStart must be this test's own (see realSelf): the
// listener's kernel-reported peer identity is this process's real one
// regardless of what reply claims, so only when that matches r does
// FenceDrained ever read reply at all.
func serveGenuineHelper(t *testing.T, dir string, r Record, reply drainWireReply) func() {
	t.Helper()
	addr := drainpeer.DialAddr(dir, r.Generation, r.Nonce, r.HelperPID, r.HelperStart)
	ln, err := net.Listen("unix", addr)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		var discard map[string]any
		_ = json.NewDecoder(conn).Decode(&discard)
		_ = json.NewEncoder(conn).Encode(reply)
	}()
	return func() { _ = ln.Close() }
}

// TestFenceDrained_GenuineHelperReplyFences proves FenceDrained fences
// only given a live reply from a kernel-verified peer that itself
// reports this exact identity drained -- never from any Record field,
// RecoverAuthorized's included, and never from an unverified
// connection (see TestFenceDrained_OrdinaryReaderWithFullStateCannotFenceWithoutGenuineReply
// for the negative of this same scenario, and
// 074508a's own fakeHelperConn/net.Pipe, since removed, for the bug
// this replaced: an unverified connection's reply alone used to be
// enough).
func TestFenceDrained_GenuineHelperReplyFences(t *testing.T) {
	dir := shortSocketDir(t)
	r := attempt()
	realSelf(t, &r)
	if err := Reserve(context.Background(), dir, r); err != nil {
		t.Fatal(err)
	}
	if err := Launch(context.Background(), dir, r, func() (int, error) { return 4242, nil }); err != nil {
		t.Fatal(err)
	}
	proven, err := RecoverAuthorized(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	reply := drainWireReply{Status: drainReplyStatus, HelperPID: proven.HelperPID, HelperStart: proven.HelperStart}
	reply.Identity.PID = proven.AgentPID
	stop := serveGenuineHelper(t, dir, proven, reply)
	defer stop()
	decision, err := FenceDrained(context.Background(), dir)
	if err != nil || decision != FencedDecision {
		t.Fatalf("FenceDrained: %v %v", decision, err)
	}
	lock, err := Acquire(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	final, err := lock.Read()
	if err != nil || final.Phase != Fenced || final.AgentPID != 4242 {
		t.Fatalf("not durably fenced: %+v %v", final, err)
	}
}

// TestFenceDrained_OrdinaryReaderWithFullStateCannotFenceWithoutGenuineReply
// proves the trust boundary is a kernel-verified live reply, never
// anything a caller reads or supplies: an ordinary caller with full,
// unredacted read access -- Acquire+Read, not merely
// RecoverAuthorized -- has every field FenceDrained itself uses
// (Attempt, Generation, Nonce, HelperPID, HelperStart, AgentPID), and
// can derive the exact socket address its own real helper would use
// (drainpeer.DialAddr is a pure function of those same public fields)
// and answer there with a reply matching every one of them -- but it is
// not, by the kernel's own report, that exact (HelperPID, HelperStart)
// process, so FenceDrained must never even read that reply, let alone
// trust it. The durable record alone, however completely read, is
// never evidence of cleanup, and no unverified connection's claim ever
// substitutes for it (contrast the now-removed fakeHelperConn/net.Pipe
// path this fixes, preserved at 074508a for reference).
func TestFenceDrained_OrdinaryReaderWithFullStateCannotFenceWithoutGenuineReply(t *testing.T) {
	dir := shortSocketDir(t)
	r := attempt()
	// A fixed, specific (PID, start time) pair: no process in this test
	// binary actually is it, which is exactly what an ordinary reader
	// of this record can never change about themselves either.
	r.HelperPID, r.HelperStart = 999999, 123456789
	if err := Reserve(context.Background(), dir, r); err != nil {
		t.Fatal(err)
	}
	if err := Launch(context.Background(), dir, r, func() (int, error) { return 4242, nil }); err != nil {
		t.Fatal(err)
	}
	lock, err := Acquire(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	full, err := lock.Read()
	_ = lock.Close()
	if err != nil {
		t.Fatal(err)
	}
	if full.Attempt == "" || full.Generation == 0 || full.Nonce == "" || full.HelperPID == 0 || full.HelperStart == 0 || full.AgentPID == 0 {
		t.Fatalf("ordinary reader did not actually obtain full launch state: %+v", full)
	}
	reply := drainWireReply{Status: drainReplyStatus, HelperPID: full.HelperPID, HelperStart: full.HelperStart}
	reply.Identity.PID = full.AgentPID
	stop := serveGenuineHelper(t, dir, full, reply)
	defer stop()
	decision, err := FenceDrained(context.Background(), dir)
	if decision != Reconcile || !errors.Is(err, ErrTransition) {
		t.Fatalf("ordinary reader's unverified, field-matching reply fenced a live launch: %v %v", decision, err)
	}
	lock2, err := Acquire(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock2.Close() }()
	final, err := lock2.Read()
	if err != nil || final.Phase != RunningPhase {
		t.Fatalf("record changed by an unverified reply: %+v %v", final, err)
	}
}

// TestFenceDrained_AlreadyFencedReverifiesAgainstCurrentRecord proves
// the already-fenced shortcut dials and kernel-verifies live evidence
// again, every time, rather than trusting the stored Fenced phase
// alone: once a helper's drain-proof listener is gone (its grace
// window elapsed, say), a retried FenceDrained on an already-fenced
// record must report Reconcile, never silently keep reporting success
// from the phase byte alone.
func TestFenceDrained_AlreadyFencedReverifiesAgainstCurrentRecord(t *testing.T) {
	dir := shortSocketDir(t)
	r := attempt()
	realSelf(t, &r)
	if err := Reserve(context.Background(), dir, r); err != nil {
		t.Fatal(err)
	}
	if err := Launch(context.Background(), dir, r, func() (int, error) { return 4242, nil }); err != nil {
		t.Fatal(err)
	}
	proven, err := RecoverAuthorized(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	reply := drainWireReply{Status: drainReplyStatus, HelperPID: proven.HelperPID, HelperStart: proven.HelperStart}
	reply.Identity.PID = proven.AgentPID
	stop := serveGenuineHelper(t, dir, proven, reply)
	if decision, err := FenceDrained(context.Background(), dir); err != nil || decision != FencedDecision {
		stop()
		t.Fatalf("fence: %v %v", decision, err)
	}
	stop()

	// The helper's listener is gone now: a retry must re-dial and fail
	// closed, not just read back the stored Fenced phase.
	if decision, err := FenceDrained(context.Background(), dir); decision != Reconcile || err == nil {
		t.Fatalf("already-fenced retry with no live helper reported success: %v %v", decision, err)
	}
	lock, err := Acquire(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	final, err := lock.Read()
	if err != nil || final.Phase != Fenced || final.AgentPID != 4242 {
		t.Fatalf("fenced record corrupted by a failed retry: %+v %v", final, err)
	}
}

// TestFenceDrained_RespectsCancellationBeforeCommit proves cancellation
// between the reply's decode and the only write never reports success,
// and never commits.
func TestFenceDrained_RespectsCancellationBeforeCommit(t *testing.T) {
	dir := shortSocketDir(t)
	r := attempt()
	realSelf(t, &r)
	if err := Reserve(context.Background(), dir, r); err != nil {
		t.Fatal(err)
	}
	if err := Launch(context.Background(), dir, r, func() (int, error) { return 4242, nil }); err != nil {
		t.Fatal(err)
	}
	proven, err := RecoverAuthorized(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	reply := drainWireReply{Status: drainReplyStatus, HelperPID: proven.HelperPID, HelperStart: proven.HelperStart}
	reply.Identity.PID = proven.AgentPID
	stop := serveGenuineHelper(t, dir, proven, reply)
	defer stop()
	ctx, cancel := context.WithCancel(context.Background())
	afterFenceDrainedReply = cancel
	defer func() { afterFenceDrainedReply = nil }()
	decision, err := FenceDrained(ctx, dir)
	if decision != Reconcile || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled fence reported success: %v %v", decision, err)
	}
	lock, err := Acquire(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	final, err := lock.Read()
	if err != nil || final.Phase != RunningPhase {
		t.Fatalf("record committed despite cancellation: %+v %v", final, err)
	}
}

// TestFenceDrained_AlreadyFencedRespectsCancellationBeforeDecision closes
// the gap TestFenceDrained_RespectsCancellationBeforeCommit only proved
// for the not-yet-fenced branch: the already-Fenced shortcut must obey
// the same documented contract ("ctx is checked again immediately
// before... a replay-eligible fence") rather than returning
// FencedDecision the moment its re-verification reply checks out,
// before ever consulting ctx.Err(). A first subtest re-verifies with no
// cancellation at all, as a success control proving this fixture's own
// genuine, serveGenuineHelper-backed reply really does re-fence when
// nothing else is wrong -- without it, the cancellation subtest below
// could pass for the wrong reason (a fixture that never fences at all).
func TestFenceDrained_AlreadyFencedRespectsCancellationBeforeDecision(t *testing.T) {
	dir := shortSocketDir(t)
	r := attempt()
	realSelf(t, &r)
	if err := Reserve(context.Background(), dir, r); err != nil {
		t.Fatal(err)
	}
	if err := Launch(context.Background(), dir, r, func() (int, error) { return 4242, nil }); err != nil {
		t.Fatal(err)
	}
	proven, err := RecoverAuthorized(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	reply := drainWireReply{Status: drainReplyStatus, HelperPID: proven.HelperPID, HelperStart: proven.HelperStart}
	reply.Identity.PID = proven.AgentPID

	stop := serveGenuineHelper(t, dir, proven, reply)
	if decision, err := FenceDrained(context.Background(), dir); err != nil || decision != FencedDecision {
		stop()
		t.Fatalf("initial fence: %v %v", decision, err)
	}
	stop()

	t.Run("success control: uncancelled re-verification still fences", func(t *testing.T) {
		stop := serveGenuineHelper(t, dir, proven, reply)
		defer stop()
		decision, err := FenceDrained(context.Background(), dir)
		if err != nil || decision != FencedDecision {
			t.Fatalf("already-fenced re-verification with a live, genuine, uncancelled reply: %v %v", decision, err)
		}
	})

	t.Run("cancellation between decode and decision denies replay", func(t *testing.T) {
		stop := serveGenuineHelper(t, dir, proven, reply)
		defer stop()
		ctx, cancel := context.WithCancel(context.Background())
		afterFenceDrainedReply = cancel
		defer func() { afterFenceDrainedReply = nil }()
		decision, err := FenceDrained(ctx, dir)
		if decision != Reconcile || !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled already-fenced re-verification reported success: %v %v", decision, err)
		}
	})

	lock, err := Acquire(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	final, err := lock.Read()
	if err != nil || final.Phase != Fenced || final.AgentPID != 4242 {
		t.Fatalf("fenced record corrupted by re-verification: %+v %v", final, err)
	}
}

func TestCoordinationActor(t *testing.T) {
	mode := os.Getenv("OWNERSHIP_ACTOR")
	if mode == "" {
		return
	}
	dir := os.Getenv("OWNERSHIP_DIR")
	if mode == "before" {
		return
	}
	if err := Reserve(context.Background(), dir, attempt()); err != nil {
		t.Fatal(err)
	}
	if mode == "reserved" {
		return
	}
	if mode == "registered" {
		if err := Launch(context.Background(), dir, attempt(), func() (int, error) { return 999, nil }); err != nil {
			t.Fatal(err)
		}
		return
	}
	if mode == "launching" {
		_ = Launch(context.Background(), dir, attempt(), func() (int, error) { return 0, errors.New("spawn uncertain") })
		return
	}
	_, _ = os.Stdout.WriteString("reserved\n")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
	err := Launch(context.Background(), dir, attempt(), func() (int, error) { return 999, os.WriteFile(filepath.Join(dir, "spawned"), []byte("yes"), 0o600) }) //nolint:gosec // fixed test marker in TempDir
	if !errors.Is(err, ErrTransition) {
		t.Fatal(err)
	}
	_, _ = os.Stdout.WriteString("fenced\n")
}
