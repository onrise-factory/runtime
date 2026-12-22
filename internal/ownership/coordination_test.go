package ownership

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

// TestFenceDrained_RequiresVerifiedProofNotBareRecord proves
// RecoverAuthorized's own Record can never be turned into proof by
// itself: NewDrainProof refuses an empty outcome/zero exit time, and
// only a real reported outcome and exit time ever fences the launch.
func TestFenceDrained_RequiresVerifiedProofNotBareRecord(t *testing.T) {
	dir := attemptDir(t)
	r := attempt()
	r.DrainSecret = "real-helper-secret"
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
	if proven.DrainSecret != "" {
		t.Fatalf("RecoverAuthorized returned the secret: %+v", proven)
	}
	if _, err := NewDrainProof(proven.Attempt, proven.Generation, proven.Nonce, proven.HelperPID, proven.HelperStart, proven.AgentPID, "", "", time.Time{}); err == nil {
		t.Fatal("empty secret/outcome/exitAt accepted as proof")
	}
	proof, err := NewDrainProof(proven.Attempt, proven.Generation, proven.Nonce, proven.HelperPID, proven.HelperStart, proven.AgentPID, r.DrainSecret, "exited", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	decision, err := FenceDrained(context.Background(), dir, proof)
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

// TestFenceDrained_CallerWithoutRealHelperSecretNeverFences proves the
// deeper form of the same bypass: a caller who has a valid
// RecoverAuthorized record (DrainSecret always redacted from it) and
// invents a plausible "success" outcome and current timestamp, but
// never actually queried the live helper and so never learned its real
// DrainSecret, can never fence the launch -- construction is refused
// outright (empty secret), and even a guessed non-empty secret is
// refused because it can never match the value durably stored here.
func TestFenceDrained_CallerWithoutRealHelperSecretNeverFences(t *testing.T) {
	dir := attemptDir(t)
	r := attempt()
	r.DrainSecret = "real-helper-secret"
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
	if _, err := NewDrainProof(proven.Attempt, proven.Generation, proven.Nonce, proven.HelperPID, proven.HelperStart, proven.AgentPID, "", "exited", time.Now()); err == nil {
		t.Fatal("no-secret fabricated proof accepted by NewDrainProof")
	}
	guessed, err := NewDrainProof(proven.Attempt, proven.Generation, proven.Nonce, proven.HelperPID, proven.HelperStart, proven.AgentPID, "guessed-secret", "exited", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if decision, err := FenceDrained(context.Background(), dir, guessed); decision != Reconcile || !errors.Is(err, ErrTransition) {
		t.Fatalf("guessed secret fenced a live launch: %v %v", decision, err)
	}
	lock, err := Acquire(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	final, err := lock.Read()
	if err != nil || final.Phase != RunningPhase {
		t.Fatalf("record changed by an unauthenticated claim: %+v %v", final, err)
	}
}

// TestFenceDrained_StaleProofNeverFalselySucceedsAgainstReplacement
// proves the already-fenced shortcut compares evidence first: once
// launch A is fenced and a fresh Reserve supersedes it with launch B,
// which is itself fenced, replaying A's own (stale but internally
// valid) proof against B's now-current Fenced record must never be
// mistaken for success.
func TestFenceDrained_StaleProofNeverFalselySucceedsAgainstReplacement(t *testing.T) {
	dir := attemptDir(t)
	a := attempt()
	a.DrainSecret = "a-secret"
	if err := Reserve(context.Background(), dir, a); err != nil {
		t.Fatal(err)
	}
	if err := Launch(context.Background(), dir, a, func() (int, error) { return 111, nil }); err != nil {
		t.Fatal(err)
	}
	provenA, err := RecoverAuthorized(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	proofA, err := NewDrainProof(provenA.Attempt, provenA.Generation, provenA.Nonce, provenA.HelperPID, provenA.HelperStart, provenA.AgentPID, a.DrainSecret, "exited", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if decision, err := FenceDrained(context.Background(), dir, proofA); err != nil || decision != FencedDecision {
		t.Fatalf("fence A: %v %v", decision, err)
	}

	b := attempt()
	b.Generation, b.Nonce, b.DrainSecret = a.Generation+1, "b-nonce", "b-secret"
	if err := Reserve(context.Background(), dir, b); err != nil {
		t.Fatal(err)
	}
	if err := Launch(context.Background(), dir, b, func() (int, error) { return 222, nil }); err != nil {
		t.Fatal(err)
	}
	provenB, err := RecoverAuthorized(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	proofB, err := NewDrainProof(provenB.Attempt, provenB.Generation, provenB.Nonce, provenB.HelperPID, provenB.HelperStart, provenB.AgentPID, b.DrainSecret, "exited", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if decision, err := FenceDrained(context.Background(), dir, proofB); err != nil || decision != FencedDecision {
		t.Fatalf("fence B: %v %v", decision, err)
	}

	if decision, err := FenceDrained(context.Background(), dir, proofA); decision != Reconcile || !errors.Is(err, ErrTransition) {
		t.Fatalf("stale proof for A against B's fenced record: %v %v", decision, err)
	}
	lock, err := Acquire(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	final, err := lock.Read()
	if err != nil || final.AgentPID != 222 {
		t.Fatalf("B's fenced record corrupted: %+v %v", final, err)
	}
}

// TestFenceDrained_RespectsCancellationBeforeCommit proves cancellation
// between proof's match check and the only write never reports success,
// and never commits.
func TestFenceDrained_RespectsCancellationBeforeCommit(t *testing.T) {
	dir := attemptDir(t)
	r := attempt()
	r.DrainSecret = "real-helper-secret"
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
	proof, err := NewDrainProof(proven.Attempt, proven.Generation, proven.Nonce, proven.HelperPID, proven.HelperStart, proven.AgentPID, r.DrainSecret, "exited", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	afterFenceDrainedMatch = cancel
	defer func() { afterFenceDrainedMatch = nil }()
	decision, err := FenceDrained(ctx, dir, proof)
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
