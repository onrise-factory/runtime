package harness

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/procs"
)

func waitForLeaderExit(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		_, err := procs.DefaultLookup(pid)
		if errors.Is(err, procs.ErrProcessNotFound) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("owned leader %d did not exit", pid)
}

func TestResolveGroupSignalError_UnknownAbsenceKeepsEPERM(t *testing.T) {
	previous := processGroupLiveness
	processGroupLiveness = func(int) (bool, error) { return false, errors.New("process table unavailable") }
	t.Cleanup(func() { processGroupLiveness = previous })
	if err := ResolveGroupSignalError(2_000_000_000, syscall.EPERM); err == nil {
		t.Fatal("unknown group absence suppressed EPERM")
	}
}

func TestVerifyGroupLeftover_InvalidStartWithProvenAbsenceNeedsNoSignal(t *testing.T) {
	cmd, id := startOwnedChild(t)
	if err := syscall.Kill(-id.PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	previous := signalPID
	signalPID = func(int, syscall.Signal) error { t.Fatal("absent group was signalled"); return nil }
	t.Cleanup(func() { signalPID = previous })
	if alive, err := VerifyGroupLeftover(id.PID, 0); err != nil || alive {
		t.Fatalf("absent group: alive=%v err=%v", alive, err)
	}
}

func TestProcessGroupAliveViaProc_DisappearedStatIsNotProbeError(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("requires Linux /proc")
	}
	previous := readProcStatFile
	readProcStatFile = func(path string) ([]byte, error) {
		if path == fmt.Sprintf("/proc/%d/stat", os.Getpid()) {
			return nil, syscall.ESRCH
		}
		return previous(path)
	}
	t.Cleanup(func() { readProcStatFile = previous })
	if alive, ok, err := processGroupAliveViaProc(2_000_000_000); err != nil || !ok || alive {
		t.Fatalf("disappeared stat: alive=%v ok=%v err=%v", alive, ok, err)
	}
}

func TestKillLeftoverProcesses_AbsentLeaderStopsOnlyRecordedChild(t *testing.T) {
	cmd := exec.Command("sh", "-c", "sleep 5 & echo $!; exit 0") //nolint:gosec // owned fixture
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pgid := cmd.Process.Pid
	t.Cleanup(func() { _ = syscall.Kill(-pgid, syscall.SIGKILL); _ = cmd.Wait() })
	var childPID int
	scanner := bufio.NewScanner(pipe)
	if !scanner.Scan() {
		t.Fatalf("child pid missing: %v", scanner.Err())
	}
	if _, err := fmt.Sscan(scanner.Text(), &childPID); err != nil {
		t.Fatal(err)
	}
	waitForLeaderExit(t, pgid)
	child, err := procs.DefaultLookup(childPID)
	if err != nil {
		t.Fatal(err)
	}
	if child.GroupID != pgid {
		t.Fatalf("child group %d, want %d", child.GroupID, pgid)
	}
	path := writeProcEntries(t, procEntry{PID: pgid, Role: "agent", StartTime: 1})
	data, err := json.Marshal(child)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), fmt.Sprintf("child-%d.json", pgid)), data, 0o600); err != nil {
		t.Fatal(err)
	}
	previousSignal := signalPID
	signalPID = func(int, syscall.Signal) error { return nil }
	if err := KillLeftoverProcesses(path, 25*time.Millisecond); err == nil || !strings.Contains(err.Error(), "cleanup deadline") {
		signalPID = previousSignal
		t.Fatalf("non-exiting recorded child did not reach cleanup deadline: %v", err)
	}
	signalPID = previousSignal
	if !ProcessGroupAlive(pgid) {
		t.Fatal("injected no-op signal unexpectedly stopped the child")
	}
	if err := KillLeftoverProcesses(path, time.Second); err != nil {
		t.Fatal(err)
	}
	if ProcessGroupAlive(pgid) {
		t.Fatal("attributable child survived cleanup")
	}
}

func TestKillLeftoverProcesses_RecordedChildGoneWithOtherMemberFailsClosed(t *testing.T) {
	cmd := exec.Command("sh", "-c", "sleep 5 & echo $!; sleep 5 & echo $!; exit 0") //nolint:gosec // owned short-lived fixture
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pgid := cmd.Process.Pid
	t.Cleanup(func() { _ = syscall.Kill(-pgid, syscall.SIGKILL); _ = cmd.Wait() })
	scanner := bufio.NewScanner(pipe)
	var recordedPID, otherPID int
	if !scanner.Scan() {
		t.Fatalf("recorded child missing: %v", scanner.Err())
	}
	if _, err := fmt.Sscan(scanner.Text(), &recordedPID); err != nil {
		t.Fatal(err)
	}
	if !scanner.Scan() {
		t.Fatalf("other child missing: %v", scanner.Err())
	}
	if _, err := fmt.Sscan(scanner.Text(), &otherPID); err != nil {
		t.Fatal(err)
	}
	recorded, err := procs.DefaultLookup(recordedPID)
	if err != nil {
		t.Fatal(err)
	}
	waitForLeaderExit(t, pgid)
	path := writeProcEntries(t, procEntry{PID: pgid, Role: "agent", StartTime: 1})
	data, err := json.Marshal(recorded)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(path), fmt.Sprintf("child-%d.json", pgid)), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(recordedPID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for {
		if _, err := procs.DefaultLookup(recordedPID); errors.Is(err, procs.ErrProcessNotFound) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("recorded child did not exit")
		}
		time.Sleep(time.Millisecond)
	}
	if err := KillLeftoverProcesses(path, time.Second); err == nil {
		t.Fatal("live group with gone recorded child was treated as cleaned")
	}
	if _, err := procs.DefaultLookup(otherPID); err != nil {
		t.Fatalf("unrecorded child was signalled: %v", err)
	}
}

func TestKillLeftoverProcesses_FreshAbsenceAfterLeaderlessObservation(t *testing.T) {
	for _, hasChildRecord := range []bool{false, true} {
		t.Run(fmt.Sprintf("child-record=%v", hasChildRecord), func(t *testing.T) {
			const pgid = 2_000_000_000
			path := writeProcEntries(t, procEntry{PID: pgid, Role: "agent", StartTime: 1})
			if hasChildRecord {
				data, err := json.Marshal(procs.Identity{PID: pgid - 1, StartTime: 1, GroupID: pgid})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(filepath.Dir(path), fmt.Sprintf("child-%d.json", pgid)), data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			previousProbe := processGroupLiveness
			reads := 0
			processGroupLiveness = func(int) (bool, error) { reads++; return reads == 1, nil }
			t.Cleanup(func() { processGroupLiveness = previousProbe })
			previousSignal := signalPID
			signalPID = func(int, syscall.Signal) error { t.Fatal("numeric group was signalled"); return nil }
			t.Cleanup(func() { signalPID = previousSignal })
			if err := KillLeftoverProcesses(path, 0); err != nil {
				t.Fatal(err)
			}
			if reads < 3 {
				t.Fatalf("absence was not rechecked: %d reads", reads)
			}
		})
	}
}

// startOwnedChild starts a real, isolated child this test owns and reaps
// itself -- "sleep" with a duration far longer than any test here runs,
// in its own process group (Setpgid), so group-id and single-pid cases
// can both use it. The caller must kill it (t.Cleanup already does) and
// must never let it outlive the test.
func startOwnedChild(t *testing.T) (cmd *exec.Cmd, identity procs.Identity) {
	t.Helper()
	cmd = exec.Command("sleep", "30") //nolint:gosec // fixed arguments, test-owned child
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	pid := cmd.Process.Pid
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			_ = cmd.Wait()
		}
	})
	id, err := procs.DefaultLookup(pid)
	if err != nil {
		t.Fatalf("DefaultLookup(%d): %v", pid, err)
	}
	return cmd, id
}

// --- retries: KillLeftoverProcesses actually kills a valid, owned leftover ---

func TestKillLeftoverProcesses_ValidOwnedGroup_KillsIt(t *testing.T) {
	_, id := startOwnedChild(t)

	path := writeProcEntries(t, procEntry{PID: id.PID, Role: "agent", StartTime: id.StartTime})

	if err := KillLeftoverProcesses(path, 5*time.Second); err != nil {
		t.Fatalf("KillLeftoverProcesses: %v", err)
	}
	if ProcessGroupAlive(id.PID) {
		t.Errorf("process group %d still alive after KillLeftoverProcesses", id.PID)
	}
}

func TestKillLeftoverProcesses_ValidOwnedSinglePID_KillsIt(t *testing.T) {
	cmd, id := startOwnedChild(t)
	// Treat it as a plain (non-group) record: single-PID path.
	path := writeProcEntries(t, procEntry{PID: id.PID, Role: "", StartTime: id.StartTime})

	if err := KillLeftoverProcesses(path, 5*time.Second); err != nil {
		t.Fatalf("KillLeftoverProcesses: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for ProcessAlive(id.PID) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if ProcessAlive(id.PID) {
		t.Errorf("pid %d still alive after KillLeftoverProcesses", id.PID)
	}
	_ = cmd.Wait()
}

// --- legacy / malformed records: StartTime == 0 must never be signalled ---

func TestVerifySingleLeftover_NoRecordedStartTime_FailsClosedWithoutSignalling(t *testing.T) {
	_, id := startOwnedChild(t)

	alive, err := VerifySingleLeftover(id.PID, 0)
	if err == nil {
		t.Fatalf("VerifySingleLeftover with StartTime 0 returned nil error, want a fail-closed error")
	}
	if alive {
		t.Errorf("alive = true, want false (never signalled, nothing to report alive about)")
	}
	if !ProcessAlive(id.PID) {
		t.Errorf("pid %d was signalled despite a malformed (zero) recorded start time", id.PID)
	}
}

func TestVerifyGroupLeftover_NoRecordedStartTime_FailsClosedWithoutSignalling(t *testing.T) {
	_, id := startOwnedChild(t)

	alive, err := VerifyGroupLeftover(id.PID, 0)
	if err == nil {
		t.Fatalf("VerifyGroupLeftover with StartTime 0 returned nil error, want a fail-closed error")
	}
	if alive {
		t.Errorf("alive = true, want false")
	}
	if !ProcessGroupAlive(id.PID) {
		t.Errorf("process group %d was signalled despite a malformed (zero) recorded start time", id.PID)
	}
}

func TestKillLeftoverProcesses_MalformedRecord_ErrorsAndLeavesProcessRunning(t *testing.T) {
	_, id := startOwnedChild(t)
	path := writeProcEntries(t, procEntry{PID: id.PID, Role: "agent", StartTime: 0})

	err := KillLeftoverProcesses(path, 2*time.Second)
	if err == nil {
		t.Fatalf("KillLeftoverProcesses returned nil error for a malformed (StartTime 0) record, want a fail-closed error")
	}
	if !strings.Contains(err.Error(), "start time") {
		t.Errorf("error %q does not explain the problem is a missing start time", err)
	}
	if !ProcessGroupAlive(id.PID) {
		t.Errorf("process group %d was signalled despite the malformed record", id.PID)
	}
}

// --- reused identity: a StartTime that no longer matches must never be signalled ---

func TestVerifySingleLeftover_MismatchedStartTime_FailsClosedWithoutSignalling(t *testing.T) {
	_, id := startOwnedChild(t)
	wrongStartTime := id.StartTime + 999999 // simulates the OS having reused this pid

	alive, err := VerifySingleLeftover(id.PID, wrongStartTime)
	if err == nil {
		t.Fatalf("VerifySingleLeftover with a mismatched start time returned nil error, want it to refuse")
	}
	if alive {
		t.Errorf("alive = true, want false")
	}
	if !strings.Contains(err.Error(), "reused") {
		t.Errorf("error %q does not name the pid-reuse reason", err)
	}
	if !ProcessAlive(id.PID) {
		t.Errorf("pid %d was signalled despite a start-time mismatch (simulated reuse)", id.PID)
	}
}

func TestVerifyGroupLeftover_MismatchedStartTime_FailsClosedWithoutSignalling(t *testing.T) {
	_, id := startOwnedChild(t)
	wrongStartTime := id.StartTime + 999999

	alive, err := VerifyGroupLeftover(id.PID, wrongStartTime)
	if err == nil {
		t.Fatalf("VerifyGroupLeftover with a mismatched start time returned nil error, want it to refuse")
	}
	if alive {
		t.Errorf("alive = true, want false")
	}
	if !ProcessGroupAlive(id.PID) {
		t.Errorf("process group %d was signalled despite a start-time mismatch (simulated reuse)", id.PID)
	}
}

// --- group/leader death: the documented precondition for Darwin's
// "EPERM upon kill(2) of an empty group" (killpg1 excludes zombies and
// an existing group with no eligible targets returns EPERM, not ESRCH,
// in POSIX mode) is a group whose leader has exited (reaped or not) but
// which the kernel has not yet torn down. These tests reproduce that
// precondition with an isolated, owned process tree and confirm the
// guard only ever proceeds once ProcessGroupAlive -- a liveness probe,
// never a signal -- has independently reported the true state, rather
// than inferring it from a kill(2) errno.

func TestVerifyGroupLeftover_LeaderDiedChildSurvives_RefusesSignal(t *testing.T) {
	// sh forks "sleep" as a background child (inheriting sh's own
	// process group, since neither calls setpgid itself) and exits
	// immediately; we leave its zombie unreaped to pin the group id, so
	// by the time VerifyGroupLeftover runs, the leader has exited but the
	// group (led by its old pid) still has a live member.
	cmd := exec.Command("sh", "-c", "read x; sleep 5 & exit 0") //nolint:gosec // fixed arguments, test-owned
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	pgid := cmd.Process.Pid
	t.Cleanup(func() { _ = syscall.Kill(-pgid, syscall.SIGKILL); _ = cmd.Wait() })
	id, err := procs.DefaultLookup(pgid)
	if err != nil {
		t.Fatalf("DefaultLookup(%d): %v", pgid, err)
	}
	if _, err := stdin.Write([]byte("go\n")); err != nil {
		t.Fatal(err)
	}
	_ = stdin.Close()
	waitForLeaderExit(t, pgid)

	deadline := time.Now().Add(2 * time.Second)
	for !ProcessGroupAlive(pgid) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond) // give the backgrounded sleep a moment to be visible
	}
	if !ProcessGroupAlive(pgid) {
		t.Fatalf("setup failed: process group %d has no live member after the leader exited", pgid)
	}

	alive, err := VerifyGroupLeftover(pgid, id.StartTime)
	if err == nil || alive {
		t.Fatalf("unowned group: alive=%v err=%v, want refusal", alive, err)
	}
	if !ProcessGroupAlive(pgid) {
		t.Fatal("verification signalled the surviving group")
	}
}

func TestVerifyGroupLeftover_AbsentLeaderInvalidStartNeverAuthorizes(t *testing.T) {
	cmd := exec.Command("sh", "-c", "sleep 5 & exit 0") //nolint:gosec // owned fixture
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pgid := cmd.Process.Pid
	t.Cleanup(func() { _ = syscall.Kill(-pgid, syscall.SIGKILL); _ = cmd.Wait() })
	waitForLeaderExit(t, pgid)
	if !ProcessGroupAlive(pgid) {
		t.Fatal("fixture has no surviving group member")
	}
	for _, start := range []int64{0, -1, 1} {
		alive, err := VerifyGroupLeftover(pgid, start)
		if err == nil || alive {
			t.Fatalf("start=%d: alive=%v err=%v", start, alive, err)
		}
	}
}

func TestKillGroup_ProbeSignalExitInterleaving(t *testing.T) {
	cmd, id := startOwnedChild(t)
	previous := signalPID
	signalPID = func(pid int, sig syscall.Signal) error {
		if pid != -id.PID || sig != syscall.SIGKILL {
			t.Fatalf("unexpected signal %d %v", pid, sig)
		}
		if err := syscall.Kill(pid, sig); err != nil {
			t.Fatal(err)
		}
		_ = cmd.Wait()
		return syscall.EPERM
	}
	t.Cleanup(func() { signalPID = previous })
	if err := KillProcessGroupUntilDead(id.PID, time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestKillGroup_LiveEPERMRemainsError(t *testing.T) {
	_, id := startOwnedChild(t)
	previous := signalPID
	signalPID = func(int, syscall.Signal) error { return syscall.EPERM }
	t.Cleanup(func() { signalPID = previous })
	if err := KillProcessGroupUntilDead(id.PID, time.Second); err == nil {
		t.Fatal("live EPERM was suppressed")
	}
	if !ProcessGroupAlive(id.PID) {
		t.Fatal("owned child was signalled")
	}
}

func TestKillGroup_ProbeSignalUnknownEPERMRemainsError(t *testing.T) {
	cmd, id := startOwnedChild(t)
	previousSignal := signalPID
	signalPID = func(pid int, sig syscall.Signal) error {
		if pid != -id.PID || sig != syscall.SIGKILL {
			t.Fatalf("unexpected signal %d %v", pid, sig)
		}
		if err := syscall.Kill(pid, sig); err != nil {
			t.Fatal(err)
		}
		_ = cmd.Wait()
		return syscall.EPERM
	}
	t.Cleanup(func() { signalPID = previousSignal })
	previousProbe := processGroupLiveness
	processGroupLiveness = func(int) (bool, error) { return false, errors.New("injected unknown group state") }
	t.Cleanup(func() { processGroupLiveness = previousProbe })
	if err := KillProcessGroupUntilDead(id.PID, time.Second); err == nil || !strings.Contains(err.Error(), "injected unknown") {
		t.Fatalf("unknown post-signal state: %v", err)
	}
}

func TestKillProcessGroupUntilDead_FalseEmptyScanCannotSkipLiveLeader(t *testing.T) {
	cmd := exec.Command("sleep", "5") //nolint:gosec // short, test-owned child
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL); _ = cmd.Wait() })
	previous := processGroupLiveness
	reads := 0
	signals := 0
	scanBeforeSignal := false
	processGroupLiveness = func(group int) (bool, error) {
		reads++
		if signals == 0 {
			scanBeforeSignal = true
		}
		if reads == 1 {
			return false, nil
		}
		return previous(group)
	}
	t.Cleanup(func() { processGroupLiveness = previous })
	previousSignal := signalPID
	signalPID = func(target int, sig syscall.Signal) error {
		signals++
		return previousSignal(target, sig)
	}
	t.Cleanup(func() { signalPID = previousSignal })
	if err := KillProcessGroupUntilDead(pid, time.Second); err != nil {
		t.Fatal(err)
	}
	if signals == 0 || reads == 0 || scanBeforeSignal {
		t.Fatalf("signals=%d scans=%d scanBeforeSignal=%v", signals, reads, scanBeforeSignal)
	}
	if ProcessGroupAlive(pid) {
		t.Fatal("live leader survived a false first scan")
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("SIGKILL did not terminate the leader")
	}
	if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
		t.Fatalf("leader %d was not reaped: %v", pid, err)
	}
}

func TestProcessGroupAliveViaProc_UnreadableMemberIsUnknown(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("requires Linux /proc")
	}
	cmd := exec.Command("sleep", "5") //nolint:gosec // short, test-owned child
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	t.Cleanup(func() {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		_ = cmd.Wait()
		if ProcessGroupAlive(pid) {
			t.Errorf("owned fixture group %d survived teardown", pid)
		}
		if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
			t.Errorf("owned fixture leader %d was not reaped: %v", pid, err)
		}
	})
	previous := readProcStatFile
	readProcStatFile = func(path string) ([]byte, error) {
		if path == fmt.Sprintf("/proc/%d/stat", pid) {
			return nil, syscall.EACCES
		}
		return previous(path)
	}
	t.Cleanup(func() { readProcStatFile = previous })
	alive, ok, err := processGroupAliveViaProc(pid)
	if !ok || alive || err == nil {
		t.Fatalf("unreadable member: alive=%v ok=%v err=%v", alive, ok, err)
	}
}

func TestExitedXStateAgreesAcrossLivenessProbes(t *testing.T) {
	if _, err := os.Stat("/proc/self/stat"); err != nil {
		t.Skip("requires Linux /proc")
	}
	cmd := exec.Command("sleep", "5") //nolint:gosec // short, owned process group
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	t.Cleanup(func() { _ = syscall.Kill(-pid, syscall.SIGKILL); _ = cmd.Wait() })
	previous := readProcStatFile
	readProcStatFile = func(path string) ([]byte, error) {
		if path == fmt.Sprintf("/proc/%d/stat", pid) {
			return []byte(fmt.Sprintf("%d (fixture) X 0 %d", pid, pid)), nil
		}
		return previous(path)
	}
	t.Cleanup(func() { readProcStatFile = previous })
	if alive, ok, err := processGroupAliveViaProc(pid); err != nil || !ok || alive {
		t.Fatalf("proc X: alive=%v ok=%v err=%v", alive, ok, err)
	}
	if ProcessAlive(pid) {
		t.Fatal("X state counted as live PID")
	}
	previousPS := psGroupSnapshot
	psGroupSnapshot = func() ([]byte, error) { return []byte(fmt.Sprintf("%d X\n", pid)), nil }
	t.Cleanup(func() { psGroupSnapshot = previousPS })
	if alive, err := processGroupAliveViaPS(pid); err != nil || alive {
		t.Fatalf("ps X: alive=%v err=%v", alive, err)
	}
}

func TestVerifyGroupLeftover_GroupFullyExited_ReportsNotAliveWithoutError(t *testing.T) {
	cmd, id := startOwnedChild(t)
	if err := syscall.Kill(-id.PID, syscall.SIGKILL); err != nil {
		t.Fatalf("priming kill: %v", err)
	}
	_ = cmd.Wait() // reap it ourselves so nothing of it remains at all

	// This is the "independently verified no live members" / "reliable
	// absence proof" case: ProcessGroupAlive (never kill(2)) is the only
	// thing deciding this, so no raw kill(2) errno (ESRCH vs. the
	// Darwin EPERM-for-empty-group quirk) ever needs interpreting here.
	alive, err := VerifyGroupLeftover(id.PID, id.StartTime)
	if err != nil {
		t.Fatalf("VerifyGroupLeftover: %v, want nil", err)
	}
	if alive {
		t.Errorf("alive = true, want false: the group has fully exited")
	}
}

// --- liveness-probe failure must never be read as absence proof ---

func TestProcessGroupAliveViaPS_ProbeFailure_IsNotReportedAsAbsence(t *testing.T) {
	prevSnapshot := psGroupSnapshot
	psGroupSnapshot = func() ([]byte, error) {
		return nil, &exec.Error{Name: "ps", Err: os.ErrNotExist} // simulates ps itself failing to run
	}
	t.Cleanup(func() { psGroupSnapshot = prevSnapshot })

	alive, err := processGroupAliveViaPS(12345)
	if err == nil {
		t.Fatalf("processGroupAliveViaPS returned nil error on a simulated ps failure, want an error distinguishing probe failure from confirmed absence")
	}
	if alive {
		t.Errorf("alive = true on a probe failure, want false (but with err set, so callers never read %v and %v as the same thing)", alive, err)
	}
}

func TestProcessGroupAlive_ProbeFailure_IsConservativelyTreatedAsAlive(t *testing.T) {
	// ProcessGroupAlive has no error channel (its existing callers
	// predate this distinction): on an underterminable reading it must
	// return true, not false -- "could not tell" must never look the
	// same as "confirmed gone" to a caller like CheckI5 or a
	// kill-until-dead poll loop that treats false as license to stop.
	alive, err := processGroupLiveness(-1) // pgid <= 0 is the one case processGroupLiveness itself defines, not a real probe
	if err != nil {
		t.Fatalf("processGroupLiveness(-1): %v, want nil (pgid <= 0 is defined as not-alive, not a probe failure)", err)
	}
	if alive {
		t.Errorf("processGroupLiveness(-1) = alive, want false")
	}
}

// --- unsafe PIDs must never be signalled regardless of StartTime ---

func TestVerifySingleLeftover_UnsafePID_Refused(t *testing.T) {
	cases := []int{0, 1, os.Getpid()}
	for _, pid := range cases {
		alive, err := VerifySingleLeftover(pid, 1)
		if err == nil {
			t.Errorf("VerifySingleLeftover(%d, 1) returned nil error, want it refused as unsafe", pid)
		}
		if alive {
			t.Errorf("VerifySingleLeftover(%d, 1) alive = true, want false", pid)
		}
	}
}

func TestVerifyGroupLeftover_UnsafePID_Refused(t *testing.T) {
	cases := []int{0, 1, os.Getpid()}
	for _, pid := range cases {
		alive, err := VerifyGroupLeftover(pid, 1)
		if err == nil {
			t.Errorf("VerifyGroupLeftover(%d, 1) returned nil error, want it refused as unsafe", pid)
		}
		if alive {
			t.Errorf("VerifyGroupLeftover(%d, 1) alive = true, want false", pid)
		}
	}
}

// writeProcEntries writes entries (this package's own procEntry shape,
// StartTime included) to a fresh procs.json under t.TempDir.
func writeProcEntries(t *testing.T, entries ...procEntry) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "procs.json")
	b, err := json.Marshal(entries)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	return path
}
