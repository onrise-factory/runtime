//go:build linux || darwin

package procs

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/drainpeer"
	"github.com/onrise-factory/runtime/internal/ownership"
)

// drainProofScenarioDirEnv names the fenced directory shared by the
// launcher and client below, two genuinely independent OS processes with
// no shared Go state.
const drainProofScenarioDirEnv = "GO_PROCS_TEST_DRAIN_PROOF_DIR"

// failf writes to stderr, never stdout: runDrainProofLauncher's stdout is
// read as the "ready <pid>" line only, so any error here must never land
// there and be misread as one.
func failf(format string, args ...any) int { fmt.Fprintf(os.Stderr, format+"\n", args...); return 1 }

// runDrainProofScenario is finding #6's regression: a launcher, a real
// separate process LaunchFenced-ing a setsid-detach agent, is SIGKILLed
// directly once ready -- a genuine loss of the original caller, not a
// same-process simulated stop -- then an independent client process,
// with no inherited LaunchHandle, reads only the persisted ownership
// record and polls RequestDrainProof. The setsid descendant's actual
// liveness is checked only once the client reports DRAINED=1.
func runDrainProofScenario() int {
	// A PID-namespace-reset PID is not unique across runs on the shared
	// host filesystem; os.MkdirTemp is.
	dir, err := os.MkdirTemp("", "dpns")
	if err != nil {
		return failf("RESULT=mkdir-error: %v", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	launcher := helperCommand("drain-proof-launcher")
	launcher.Env = append(launcher.Env, drainProofScenarioDirEnv+"="+dir)
	stdout, err := launcher.StdoutPipe()
	if err != nil {
		return failf("RESULT=pipe-error: %v", err)
	}
	if err := launcher.Start(); err != nil {
		return failf("RESULT=launcher-start-error: %v", err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		return failf("RESULT=launcher-ready-error: %v", err)
	}
	descendantPID := parseDescendantPIDOrZero(line)
	if descendantPID == 0 {
		return failf("RESULT=parse-error: %s", line)
	}
	// Simulate the original caller crashing: SIGKILL it directly, with no
	// chance to run deferred cleanup, closing every fd it held -- exactly
	// as a real crash would.
	if err := launcher.Process.Kill(); err != nil {
		return failf("RESULT=kill-error: %v", err)
	}
	_ = launcher.Wait()

	client := helperCommand("drain-proof-client")
	client.Env = append(client.Env, drainProofScenarioDirEnv+"="+dir)
	out, err := client.CombinedOutput()
	if err != nil || !bytes.Contains(out, []byte("DRAINED=1")) {
		return failf("RESULT=client-error: %v\n%s", err, out)
	}
	exists, state, err := rawProcState(descendantPID)
	if err != nil {
		return failf("RESULT=state-check-error pid=%d err=%v", descendantPID, err)
	}
	if exists && state != "Z" && state != "X" {
		return failf("RESULT=descendant-still-alive pid=%d state=%s", descendantPID, state)
	}
	fmt.Println("RESULT=ok")
	return 0
}

func runDrainProofLauncher() int {
	dir := os.Getenv(drainProofScenarioDirEnv)
	permit := ownership.Record{Attempt: filepath.Base(dir), Generation: 1, Nonce: "scenario-nonce"}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	h, err := LaunchFenced(ctx, helperCommand("waitability-child-fast"), helperCommand("setsid-detach"), dir, permit)
	if err != nil {
		return failf("%v", err)
	}
	line, err := bufio.NewReader(h.Stdout).ReadString('\n')
	if err != nil {
		return failf("%v", err)
	}
	fmt.Print(line)
	select {}
}

// runDrainProofClient is the independent replacement process: it never
// saw the launcher's LaunchHandle or pipes, only the durably persisted
// ownership record this directory names.
func runDrainProofClient() int {
	dir := os.Getenv(drainProofScenarioDirEnv)
	lock, err := ownership.Acquire(context.Background(), dir)
	if err != nil {
		return failf("client-error: %v", err)
	}
	record, err := lock.Read()
	_ = lock.Close()
	if err != nil {
		return failf("client-error: %v", err)
	}
	req := DrainProofRequest{HelperPID: record.HelperPID, HelperStart: record.HelperStart, Generation: record.Generation, Nonce: record.Nonce, AgentPID: record.AgentPID}
	deadline := time.Now().Add(15 * time.Second)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		reply, err := RequestDrainProof(ctx, dir, req)
		cancel()
		if err == nil && reply.Status == DrainProofDrained {
			fmt.Println("DRAINED=1")
			return 0
		}
		if time.Now().After(deadline) {
			return failf("client-error: deadline, last reply=%+v err=%v", reply, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// shortTempDir returns a short-named directory outside t.TempDir(), whose
// own path already embeds the full test name and can alone exceed
// AF_UNIX's sun_path limit (108 bytes on Linux) well before any of this
// package's own code runs.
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
// every test in this file: on Darwin the drain-proof listener still binds
// to a filesystem path, which a long enough t.TempDir() path alone can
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

// launchFencedWithAgent starts a fenced launch with agentMode under a
// bounded ctx and returns the ready record read from disk -- the way a
// brand new process, never seeing h, would obtain it.
//
// A "waitability-child-fast" agent exits as fast as fork+exec itself, which
// lets LaunchFenced's own Start-to-Getpgid identity verification
// occasionally race that exit on a loaded runner and read a stale,
// not-yet-settled zombie snapshot (CI finding, GH job 158442736695:
// "agent group unverified: group=0 error=procs: identity no longer matches
// a live process" from testCancellationAfterReadFailsClosed's
// "uncertain (no full coverage)" case). "block-until-stdin-eof" blocks on
// its own stdin -- no fallible setup before that wait, unlike
// "mark-start-wait-exit" -- so it is provably still alive while
// LaunchFenced verifies it; closing h.Stdin right after a successful
// LaunchFenced then lets it exit immediately, same as
// "waitability-child-fast" would, without racing the check.
func launchFencedWithAgent(t *testing.T, agentMode string) (context.Context, string, ownership.Record, *LaunchHandle) {
	t.Helper()
	dir, permit := shortFencedAttempt(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	agent := helperCommand(agentMode)
	deterministicFastExit := agentMode == "waitability-child-fast"
	if deterministicFastExit {
		agent = helperCommand("block-until-stdin-eof")
	}
	h, err := LaunchFenced(ctx, helperCommand("waitability-child-fast"), agent, dir, permit)
	if h != nil {
		// Register before either fatal path below -- the error check
		// right after, and recordFromDisk's own t.Fatalf on a record
		// read failure -- because LaunchFenced can return a nonnil
		// handle together with a nonnil error (e.g. an
		// ownership-registration failure after a genuine spawn): a
		// deterministicFastExit agent is already blocked on its own
		// stdin at that point, with nothing else ever closing it.
		// Close only releases local pipe fds and never itself signals
		// the process, which is exactly what lets that agent see EOF
		// and exit on its own instead of leaking as a live process.
		t.Cleanup(h.Close)
	}
	if err != nil {
		t.Fatalf("LaunchFenced: %v", err)
	}
	if deterministicFastExit {
		if err := h.Stdin.Close(); err != nil {
			t.Fatalf("closing agent stdin to let it exit: %v", err)
		}
	}
	return ctx, dir, recordFromDisk(t, dir), h
}

// TestRequestDrainProof_DrainedImpliesSetsidDescendantGoneOnLinux: on
// Linux, DrainProofDrained must not be reported while a setsid(2)
// descendant the leader spawned, then adopted once the leader died, is
// still alive.
func TestRequestDrainProof_DrainedImpliesSetsidDescendantGoneOnLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("subreaper-based adoption is Linux-only; Darwin keeps the pinned group-only limitation")
	}
	orig := drainProofGrace
	drainProofGrace = 200 * time.Millisecond
	defer func() { drainProofGrace = orig }()

	ctx, dir, record, h := launchFencedWithAgent(t, "setsid-detach")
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
	req := DrainProofRequest{HelperPID: record.HelperPID, HelperStart: record.HelperStart, Generation: record.Generation, Nonce: record.Nonce, AgentPID: record.AgentPID}

	h.requestStop()
	if reply := pollDrainProofConcluded(ctx, t, dir, req); reply.Status != DrainProofDrained {
		t.Fatalf("never observed DrainProofDrained: %+v", reply)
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

	ctx, dir, record, h := launchFencedWithAgent(t, "sleep-ignore-term")
	h.requestStop()
	_, _ = h.Wait(ctx)

	req := DrainProofRequest{HelperPID: record.HelperPID, HelperStart: record.HelperStart, Generation: record.Generation, Nonce: record.Nonce, AgentPID: record.AgentPID + 1}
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

	ctx, dir, record, h := launchFencedWithAgent(t, "waitability-child-fast")
	if code, err := h.Wait(ctx); err != nil || code != 0 {
		t.Fatalf("Wait: code=%d err=%v", code, err)
	}
	// Past the grace window the helper has exited and released its
	// listener; a query must fail to connect, never report drained from
	// a stale or reused address.
	time.Sleep(2 * time.Second)
	req := DrainProofRequest{HelperPID: record.HelperPID, HelperStart: record.HelperStart, Generation: record.Generation, Nonce: record.Nonce, AgentPID: record.AgentPID}
	if _, err := RequestDrainProof(ctx, dir, req); err == nil {
		t.Fatal("expected a connection error once the helper's grace window has elapsed")
	}
	h.Close()
}

func TestDrainProofServer_NilReceiverIsSafeForNonFencedLaunch(t *testing.T) {
	var s *drainProofServer
	s.setAgent(Identity{PID: 1, StartTime: 1, GroupID: 1}, false)
	s.conclude("exited", time.Now(), true)
	srv, stop := startDrainProofServer("", ownership.Record{}, true)
	if srv != nil {
		t.Fatalf("startDrainProofServer(\"\", ...) = %v, want nil", srv)
	}
	stop()
}

// TestDrainProofServer_Handle_StateMachine pins, cheaply and
// deterministically, the exact transition every finding depends on:
// never Drained before conclude(drained=true), and never with
// registrationFailed or !fullCoverage set.
func TestDrainProofServer_Handle_StateMachine(t *testing.T) {
	srv := &drainProofServer{helperPID: 1, helperStart: 2, generation: 3, nonce: "n", fullCoverage: true}
	req := DrainProofRequest{HelperPID: 1, HelperStart: 2, Generation: 3, Nonce: "n", AgentPID: 42}
	check := func(want DrainProofStatus) {
		t.Helper()
		if got := srv.handle(req).Status; got != want {
			t.Fatalf("status = %q, want %q", got, want)
		}
	}
	check(DrainProofPending)
	srv.setAgent(Identity{PID: 42, StartTime: 9, GroupID: 42}, false)
	check(DrainProofPending)
	srv.conclude("exited", time.Now(), false)
	check(DrainProofUncertain)
	srv.conclude("exited", time.Now(), true)
	check(DrainProofDrained)
	srv.fullCoverage = false
	check(DrainProofUncertain)
	srv.fullCoverage, srv.registrationFailed = true, true
	check(DrainProofUncertain)
}

// pins the fix for AF_UNIX's sun_path limit (108 bytes on Linux): a
// fencedDir long enough to fail the old filesystem-path listener must
// still get a genuinely working socket via Linux's abstract namespace --
// never a silent no-op denying a legitimate recovery its proof.
func TestStartDrainProofServer_LongFencedDirStillUsableOnLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("abstract-namespace addressing is Linux-only; Darwin keeps its pinned filesystem-path limitation")
	}
	dir := filepath.Join(shortTempDir(t), strings.Repeat("x", 200))
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	permit := ownership.Record{HelperPID: os.Getpid(), HelperStart: mustStartTime(t, os.Getpid()), Generation: 1, Nonce: "n"}
	srv, stop := startDrainProofServer(dir, permit, true)
	if srv == nil {
		t.Fatal("startDrainProofServer with an over-length path = nil, want a usable server on Linux")
	}
	defer stop()

	req := DrainProofRequest{HelperPID: permit.HelperPID, HelperStart: permit.HelperStart, Generation: permit.Generation, Nonce: permit.Nonce, AgentPID: 7}
	srv.setAgent(Identity{PID: 7, StartTime: 1, GroupID: 7}, false)
	srv.conclude("exited", time.Now(), true)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	reply, err := RequestDrainProof(ctx, dir, req)
	if err != nil {
		t.Fatalf("RequestDrainProof over a long fencedDir: %v", err)
	}
	if reply.Status != DrainProofDrained {
		t.Fatalf("status = %q, want drained", reply.Status)
	}
}

func TestRequestDrainProof_UnreachableDirIsConnectionErrorNeverSuccess(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := RequestDrainProof(ctx, shortTempDir(t), DrainProofRequest{HelperPID: 1, HelperStart: 1, Generation: 1, Nonce: "n", AgentPID: 1})
	if err == nil {
		t.Fatal("expected a dial error for a directory with no drain-proof listener")
	}
}

// proves finding #1: a real, live process (this one) answers at the
// exact address RequestDrainProof would dial, but is not -- by kernel
// peer-identity -- the named helper incarnation, so it must be rejected
// before ever writing the request's Nonce or Generation.
func TestRequestDrainProof_RejectsSwappedPeerBeforeSendingRequestSecrets(t *testing.T) {
	dir := shortTempDir(t)
	req := DrainProofRequest{HelperPID: 1, HelperStart: 999999999, Generation: 1, Nonce: "n", AgentPID: 1}
	addr := drainpeer.DialAddr(dir, req.Generation, req.Nonce, req.HelperPID, req.HelperStart)
	ln, err := net.Listen("unix", addr)
	if err != nil {
		t.Fatalf("net.Listen(%q): %v", addr, err)
	}
	defer func() { _ = ln.Close() }()
	sentBytes := make(chan int, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_ = conn.SetReadDeadline(time.Now().Add(time.Second))
		n, _ := conn.Read(make([]byte, 1))
		sentBytes <- n
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := RequestDrainProof(ctx, dir, req); !errors.Is(err, ErrDrainProofPeerUnverified) {
		t.Fatalf("err = %v, want ErrDrainProofPeerUnverified", err)
	}
	select {
	case n := <-sentBytes:
		if n > 0 {
			t.Fatal("RequestDrainProof sent request bytes to an unverified peer")
		}
	case <-time.After(time.Second):
	}
}

// pollDrainProofConcluded polls until a reply past DrainProofPending.
func pollDrainProofConcluded(ctx context.Context, t *testing.T, dir string, req DrainProofRequest) DrainProofReply {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		reply, err := RequestDrainProof(ctx, dir, req)
		if err == nil && reply.Status != DrainProofPending {
			return reply
		}
		if time.Now().After(deadline) {
			t.Fatalf("never concluded: reply=%+v err=%v", reply, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// covers findings #2 (ownership registration failure) and #3 (no full
// coverage on this platform): genuine cleanup, yet never Drained.
func TestRequestDrainProof_FailsClosedDespiteGenuineCleanup(t *testing.T) {
	origGrace := drainProofGrace
	drainProofGrace = 300 * time.Millisecond
	defer func() { drainProofGrace = origGrace }()

	t.Run("ownership registration failed", func(t *testing.T) {
		origFault := launchOwnershipRunningFault
		launchOwnershipRunningFault = true
		defer func() { launchOwnershipRunningFault = origFault }()

		dir, permit := shortFencedAttempt(t)
		var early ownership.Record
		beforeLaunchAuthorization = func() { early = recordFromDisk(t, dir) }
		defer func() { beforeLaunchAuthorization = nil }()

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		h, err := LaunchFenced(ctx, helperCommand("waitability-child-fast"), helperCommand("waitability-child-fast"), dir, permit)
		if err == nil {
			t.Fatal("LaunchFenced: want an error reflecting the injected ownership registration failure")
		}
		agentPID := h.PID()
		if agentPID == 0 || early.HelperPID == 0 {
			t.Fatalf("missing identity to build request: agentPID=%d early=%+v", agentPID, early)
		}
		if _, err := h.Wait(ctx); err != nil {
			t.Fatalf("Wait: %v", err)
		}
		req := DrainProofRequest{HelperPID: early.HelperPID, HelperStart: early.HelperStart, Generation: early.Generation, Nonce: early.Nonce, AgentPID: agentPID}
		if reply := pollDrainProofConcluded(ctx, t, dir, req); reply.Status != DrainProofUncertain {
			t.Fatalf("status = %q, want uncertain despite genuine cleanup", reply.Status)
		}
		h.Close()
	})

	t.Run("no full coverage on this platform", func(t *testing.T) {
		origCoverage := drainProofFullCoverage
		drainProofFullCoverage = false
		defer func() { drainProofFullCoverage = origCoverage }()

		ctx, dir, record, h := launchFencedWithAgent(t, "waitability-child-fast")
		if code, err := h.Wait(ctx); err != nil || code != 0 {
			t.Fatalf("Wait: code=%d err=%v", code, err)
		}
		req := DrainProofRequest{HelperPID: record.HelperPID, HelperStart: record.HelperStart, Generation: record.Generation, Nonce: record.Nonce, AgentPID: record.AgentPID}
		if reply := pollDrainProofConcluded(ctx, t, dir, req); reply.Status != DrainProofUncertain {
			t.Fatalf("status = %q, want uncertain without full coverage despite genuine cleanup", reply.Status)
		}
		h.Close()
	})
}

// is finding #4: an already-decoded reply must never be trusted once ctx
// is done. Forced both ways so Linux also exercises the no-coverage path.
func TestRequestDrainProof_CancellationAfterReadFailsClosed(t *testing.T) {
	t.Run("drained", func(t *testing.T) { testCancellationAfterReadFailsClosed(t, true) })
	t.Run("uncertain (no full coverage)", func(t *testing.T) { testCancellationAfterReadFailsClosed(t, false) })
}

func testCancellationAfterReadFailsClosed(t *testing.T, fullCoverage bool) {
	origCoverage, origGrace := drainProofFullCoverage, drainProofGrace
	drainProofFullCoverage, drainProofGrace = fullCoverage, 2*time.Second
	defer func() { drainProofFullCoverage, drainProofGrace = origCoverage, origGrace }()
	wantConcluded := DrainProofUncertain
	if fullCoverage {
		wantConcluded = DrainProofDrained
	}
	ctx, dir, record, h := launchFencedWithAgent(t, "waitability-child-fast")
	if code, err := h.Wait(ctx); err != nil || code != 0 {
		t.Fatalf("Wait: code=%d err=%v", code, err)
	}
	req := DrainProofRequest{HelperPID: record.HelperPID, HelperStart: record.HelperStart, Generation: record.Generation, Nonce: record.Nonce, AgentPID: record.AgentPID}
	if reply := pollDrainProofConcluded(ctx, t, dir, req); reply.Status != wantConcluded {
		t.Fatalf("status = %q, want %q before testing the cancellation race", reply.Status, wantConcluded)
	}

	reqCtx, reqCancel := context.WithCancel(context.Background())
	hookFired := false
	afterDrainProofDecode = func() { hookFired = true; reqCancel() }
	defer func() { afterDrainProofDecode = nil }()
	_, err := RequestDrainProof(reqCtx, dir, req)
	if !hookFired {
		t.Fatal("afterDrainProofDecode never fired: the cancellation race was never exercised")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled, not a generic connection error", err)
	}
	h.Close()
}
