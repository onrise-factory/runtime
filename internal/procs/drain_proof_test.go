//go:build linux || darwin

package procs

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/ownership"
)

// shortTempDir returns a short-named directory outside t.TempDir(), whose
// own path already embeds the full test name and can alone exceed
// AF_UNIX's sun_path limit (108 bytes on Linux) well before any of this
// package's own code runs -- see
// TestStartDrainProofServer_PathTooLongForUnixSocketIsNonFatal, which
// pins that exact, real failure mode deliberately instead of letting it
// happen by accident to a long-named test like this file very nearly did.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dp")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// shortFencedAttempt is fencedAttempt's own short-path equivalent, for
// every test in this file: each one depends on the drain-proof listener
// actually binding, which a long enough t.TempDir() path alone can
// already prevent.
func shortFencedAttempt(t *testing.T) (string, ownership.Record) {
	t.Helper()
	dir := filepath.Join(shortTempDir(t), "a")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir, ownership.Record{Attempt: "a", Generation: 1, Nonce: "test-nonce"}
}

// recordFromDisk reads dir's persisted ownership record the way a brand
// new process -- one that never saw the original LaunchHandle or any of
// its pipes -- would, to build the exact DrainProofRequest that names this
// attempt and agent.
func recordFromDisk(t *testing.T, dir string) ownership.Record {
	t.Helper()
	lock, err := ownership.Acquire(context.Background(), dir)
	if err != nil {
		t.Fatalf("ownership.Acquire: %v", err)
	}
	defer func() { _ = lock.Close() }()
	r, err := lock.Read()
	if err != nil {
		t.Fatalf("ownership.Read: %v", err)
	}
	return r
}

func TestRequestDrainProof_NewProcessObtainsProofAfterLeaderCrash(t *testing.T) {
	orig := drainProofGrace
	drainProofGrace = 200 * time.Millisecond
	defer func() { drainProofGrace = orig }()

	dir, permit := shortFencedAttempt(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	h, err := LaunchFenced(ctx, helperCommand("waitability-child-fast"), helperCommand("sleep-ignore-term"), dir, permit)
	if err != nil {
		t.Fatalf("LaunchFenced: %v", err)
	}

	// The record on disk is the only thing a brand new process has: it
	// never saw h or any pipe h owns.
	record := recordFromDisk(t, dir)
	if record.AgentPID == 0 || record.HelperPID == 0 {
		t.Fatalf("record missing identity: %+v", record)
	}
	req := DrainProofRequest{HelperPID: record.HelperPID, HelperStart: record.HelperStart, Generation: record.Generation, Nonce: record.Nonce, AgentPID: record.AgentPID}

	// Simulate the original caller crashing: close its pipes without
	// asking the agent to stop through the normal Run path. Closing h's
	// stop pipe write end is exactly what an OS-level process crash
	// does to that fd, and is what the dedicated launch parent reacts
	// to.
	h.requestStop()

	deadline := time.Now().Add(5 * time.Second)
	var reply DrainProofReply
	for {
		reply, err = RequestDrainProof(ctx, dir, req)
		if err == nil && reply.Status == DrainProofDrained {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("never observed DrainProofDrained: reply=%+v err=%v", reply, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if reply.Identity.PID != record.AgentPID {
		t.Fatalf("reply identity = %+v, want PID %d", reply.Identity, record.AgentPID)
	}

	h.Close()
}

// TestRequestDrainProof_DrainedImpliesSetsidDescendantGoneOnLinux is the
// drain-proof regression for the exact Factory #100 case this task names:
// on Linux, where the dedicated launch parent is a subreaper,
// DrainProofDrained must not be reported while a setsid(2) descendant the
// leader spawned -- then adopted by this helper once the leader died --
// is still alive. It directly checks the descendant's own liveness
// against the Status this package's own public API returned, rather than
// trusting reapAdoptedDescendants' internals.
func TestRequestDrainProof_DrainedImpliesSetsidDescendantGoneOnLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("subreaper-based adoption is Linux-only; Darwin keeps the pinned group-only limitation")
	}
	orig := drainProofGrace
	drainProofGrace = 200 * time.Millisecond
	defer func() { drainProofGrace = orig }()

	dir, permit := shortFencedAttempt(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	h, err := LaunchFenced(ctx, helperCommand("waitability-child-fast"), helperCommand("setsid-detach"), dir, permit)
	if err != nil {
		t.Fatalf("LaunchFenced: %v", err)
	}
	line, err := bufio.NewReader(h.Stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("waiting for agent ready signal: %v", err)
	}
	descendantPID := parseDescendantPID(t, line)
	t.Cleanup(func() {
		if !processGone(descendantPID) {
			killAndReap(t, descendantPID)
		}
	})

	record := recordFromDisk(t, dir)
	req := DrainProofRequest{HelperPID: record.HelperPID, HelperStart: record.HelperStart, Generation: record.Generation, Nonce: record.Nonce, AgentPID: record.AgentPID}

	h.requestStop()

	deadline := time.Now().Add(10 * time.Second)
	var reply DrainProofReply
	for {
		reply, err = RequestDrainProof(ctx, dir, req)
		if err == nil && reply.Status == DrainProofDrained {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("never observed DrainProofDrained: reply=%+v err=%v", reply, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !processGone(descendantPID) {
		t.Fatalf("DrainProofDrained reported while setsid descendant %d is still alive", descendantPID)
	}

	h.Close()
}

func TestRequestDrainProof_MismatchedIdentityNeverReportsDrained(t *testing.T) {
	orig := drainProofGrace
	drainProofGrace = 500 * time.Millisecond
	defer func() { drainProofGrace = orig }()

	dir, permit := shortFencedAttempt(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	h, err := LaunchFenced(ctx, helperCommand("waitability-child-fast"), helperCommand("sleep-ignore-term"), dir, permit)
	if err != nil {
		t.Fatalf("LaunchFenced: %v", err)
	}
	record := recordFromDisk(t, dir)
	h.requestStop()
	_, _ = h.Wait(ctx)

	wrongAgentPID := record.AgentPID + 1
	req := DrainProofRequest{HelperPID: record.HelperPID, HelperStart: record.HelperStart, Generation: record.Generation, Nonce: record.Nonce, AgentPID: wrongAgentPID}
	reply, err := RequestDrainProof(ctx, dir, req)
	if err != nil {
		t.Fatalf("RequestDrainProof: %v", err)
	}
	if reply.Status != DrainProofMismatch {
		t.Fatalf("status = %q, want mismatch for a request naming the wrong agent PID", reply.Status)
	}

	h.Close()
}

func TestRequestDrainProof_HelperGoneAfterGraceIsConnectionErrorNotSuccess(t *testing.T) {
	orig := drainProofGrace
	drainProofGrace = 50 * time.Millisecond
	defer func() { drainProofGrace = orig }()

	dir, permit := shortFencedAttempt(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	h, err := LaunchFenced(ctx, helperCommand("waitability-child-fast"), helperCommand("waitability-child-fast"), dir, permit)
	if err != nil {
		t.Fatalf("LaunchFenced: %v", err)
	}
	record := recordFromDisk(t, dir)
	if _, err := h.Wait(ctx); err != nil {
		t.Fatalf("Wait: %v", err)
	}
	// Past the grace window the helper process itself has exited and
	// removed its socket; a query must fail to connect, never silently
	// report drained from a stale or reused path.
	time.Sleep(2 * time.Second)

	req := DrainProofRequest{HelperPID: record.HelperPID, HelperStart: record.HelperStart, Generation: record.Generation, Nonce: record.Nonce, AgentPID: record.AgentPID}
	_, err = RequestDrainProof(ctx, dir, req)
	if err == nil {
		t.Fatal("expected a connection error once the helper's grace window has elapsed")
	}

	h.Close()
}

func TestDrainProofServer_NilReceiverIsSafeForNonFencedLaunch(t *testing.T) {
	var s *drainProofServer
	s.setAgent(Identity{PID: 1, StartTime: 1, GroupID: 1})
	s.conclude("exited", time.Now(), true)
	srv, stop := startDrainProofServer("", ownership.Record{})
	if srv != nil {
		t.Fatalf("startDrainProofServer(\"\", ...) = %v, want nil", srv)
	}
	stop()
}

// TestStartDrainProofServer_PathTooLongForUnixSocketIsNonFatal pins a
// real constraint discovered while building this feature: AF_UNIX's
// sun_path is capped at 108 bytes on Linux (104 on BSD/Darwin), and a
// fenced attempt directory deep or long enough to exceed that, once
// drainProofSocketName is appended, must never fail the launch itself or
// be mistaken for anything but "no drain-proof capability for this
// attempt" -- startDrainProofServer's documented, non-fatal fallback.
func TestStartDrainProofServer_PathTooLongForUnixSocketIsNonFatal(t *testing.T) {
	dir := filepath.Join(shortTempDir(t), strings.Repeat("x", 200))
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	srv, stop := startDrainProofServer(dir, ownership.Record{HelperPID: 1, HelperStart: 1, Generation: 1, Nonce: "n"})
	if srv != nil {
		t.Fatalf("startDrainProofServer with an over-length path = %v, want nil", srv)
	}
	stop()
}

func TestRequestDrainProof_UnreachableDirIsConnectionErrorNeverSuccess(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := RequestDrainProof(ctx, shortTempDir(t), DrainProofRequest{HelperPID: 1, HelperStart: 1, Generation: 1, Nonce: "n", AgentPID: 1})
	if err == nil {
		t.Fatal("expected a dial error for a directory with no drain-proof listener")
	}
}
