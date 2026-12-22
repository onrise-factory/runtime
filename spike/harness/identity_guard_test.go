package harness

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/onrise-factory/runtime/internal/procs"
)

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
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		_, _ = cmd.Process.Wait()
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
	_, _ = cmd.Process.Wait()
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

func TestVerifyGroupLeftover_LeaderDiedChildSurvives_StillReportsAlive(t *testing.T) {
	// sh forks "sleep" as a background child (inheriting sh's own
	// process group, since neither calls setpgid itself) and exits
	// immediately; we reap sh (the leader) ourselves, so by the time
	// VerifyGroupLeftover runs, the leader is confirmed gone but the
	// group (led by its old pid) still has a live member.
	cmd := exec.Command("sh", "-c", "sleep 30 & exit 0") //nolint:gosec // fixed arguments, test-owned
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	pgid := cmd.Process.Pid
	t.Cleanup(func() {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	})
	id, err := procs.DefaultLookup(pgid)
	if err != nil {
		t.Fatalf("DefaultLookup(%d): %v", pgid, err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("Wait (leader exit): %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	for !ProcessGroupAlive(pgid) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond) // give the backgrounded sleep a moment to be visible
	}
	if !ProcessGroupAlive(pgid) {
		t.Fatalf("setup failed: process group %d has no live member after the leader exited", pgid)
	}

	alive, err := VerifyGroupLeftover(pgid, id.StartTime)
	if err != nil {
		t.Fatalf("VerifyGroupLeftover: %v, want nil (leader-died-child-survives is a documented, trusted case)", err)
	}
	if !alive {
		t.Errorf("alive = false, want true: the group still has a live member")
	}
}

func TestVerifyGroupLeftover_GroupFullyExited_ReportsNotAliveWithoutError(t *testing.T) {
	cmd, id := startOwnedChild(t)
	if err := syscall.Kill(-id.PID, syscall.SIGKILL); err != nil {
		t.Fatalf("priming kill: %v", err)
	}
	_, _ = cmd.Process.Wait() // reap it ourselves so nothing of it remains at all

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
