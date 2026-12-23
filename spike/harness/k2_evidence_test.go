package harness

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestK2FailureEvidenceReportsWriterAndRecoveryOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name, edits, resume string
		want                []string
	}{
		{"both writers", "edited by original\nedited by replay\n", "1", []string{"original=1", "replay=1", "unknown=0", "resume_exit=1", "I4=false", "I5=true"}},
		{"unknown writer", "unexpected contents\n", "0", []string{"original=0", "replay=0", "unknown=1", "resume_exit=0"}},
		{"missing evidence", "", "", []string{"edit_file=missing", "resume_exit=unknown"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			worktree := filepath.Join(home, "worktree")
			if err := os.Mkdir(worktree, 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.edits != "" {
				if err := os.WriteFile(filepath.Join(worktree, "agent-edit.txt"), []byte(tc.edits), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.resume != "" {
				if err := os.WriteFile(filepath.Join(home, "k2-resume-outcome.txt"), []byte(tc.resume), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			rec := &RunRecord{Pass: false, FailedInvariant: "I2", Detail: "dirty worktree", InvariantResults: map[string]bool{"I4": false, "I5": true}}
			detail := k2FailureEvidence(rec, home, worktree, "")
			for _, want := range tc.want {
				if !strings.Contains(detail, want) {
					t.Errorf("failure detail %q missing %q", detail, want)
				}
			}
			if !strings.Contains(detail, "resume_stage=none") {
				t.Errorf("failure detail %q missing default resume_stage", detail)
			}
			if rec.Detail != "dirty worktree" {
				t.Errorf("record detail changed: %q", rec.Detail)
			}
		})
	}
}

// TestK2FailureEvidenceReportsResumeStage proves k2FailureEvidence passes
// its resumeStage argument through verbatim (the non-empty case) instead
// of always collapsing to the "none" default -- the half of Factory #100's
// discriminator gap that lives in this package, once the resumed child's
// own stderr has already been reduced to a bounded classification by
// classifyChildStderr (see TestClassifyChildStderr_ResumeStage below).
func TestK2FailureEvidenceReportsResumeStage(t *testing.T) {
	home := t.TempDir()
	worktree := filepath.Join(home, "worktree")
	if err := os.Mkdir(worktree, 0o700); err != nil {
		t.Fatal(err)
	}
	rec := &RunRecord{Pass: false, FailedInvariant: "I2", Detail: "dirty worktree", InvariantResults: map[string]bool{"I4": false, "I5": true}}
	const want = "engine-harness: action failed (op=resume engine=engine-adapter stage=open class=EPERM)"
	detail := k2FailureEvidence(rec, home, worktree, want)
	if !strings.Contains(detail, "resume_stage="+want) {
		t.Errorf("failure detail %q missing resume_stage=%q", detail, want)
	}
}

// TestK2FailureEvidenceNeverLeaksStatusOrI4Prose is the regression for
// review pass 1's finding: k2FailureEvidence's resumeStage parameter must
// never be fed runRestartTrackingStatus's i4detail, which still embeds
// CheckI4's own unvalidated status text (a string the runtime-under-test
// child fully controls over fd 3 -- killpoint.go's Announcer.Status,
// invariant.go's CheckI4) and exit-description prose, even when I2 (not
// I4) is the invariant this evidence line exists for.
//
// CheckI4 (invariant.go:335) embeds that status via "%q", i.e.
// fmt.Sprintf's Go-quoting (strconv.Quote): double quotes, backslashes and
// control bytes in the raw status are escaped, so i4detail never contains
// the raw status's own bytes verbatim once it needs escaping -- only its
// %q-quoted form does. Review pass 2's correction: the test must assert
// against that quoted form (computed the same way CheckI4 computes it,
// not hand-guessed), and the leak check on k2FailureEvidence's own output
// must cover both the raw and the %q-escaped form, since either could
// appear depending on what a future caller passes.
//
// It also ties the assertion to the real production classification step,
// not a hand-built stand-in: resumeStage is derived by calling
// classifyChildStderr -- the exact function runRestartTrackingStatus's
// own !sawStatus branch calls on a resumed child's captured stderr --
// against a representative k2TagResumeStage-shaped stderr line, so this
// proves the actual classification -> evidence connection, not merely
// that k2FailureEvidence echoes whatever string it is handed.
func TestK2FailureEvidenceNeverLeaksStatusOrI4Prose(t *testing.T) {
	maliciousStatuses := []string{
		`engine-harness: action "resume" on engine "engine-adapter" failed: k2-resume-stage=open class=EPERM: /etc/shadow`,
		"/Users/ci-runner/secret/attempt/home/worktree/agent-edit.txt",
		strings.Repeat("Z", 5000),
		"status\x00with\x01control\x02characters",
	}
	for _, status := range maliciousStatuses {
		status := status
		t.Run(fmt.Sprintf("status-%d-bytes", len(status)), func(t *testing.T) {
			calls := 0
			poll := func() (string, error) {
				calls++
				return status, nil
			}
			i4ok, i4detail := CheckI4(poll, 5*time.Millisecond)
			if i4ok {
				t.Fatalf("CheckI4(%q) unexpectedly reported recovery", status)
			}
			// The exact rendering CheckI4 itself uses (invariant.go:335's
			// "status %q had not recovered..."), not a guess at how Go
			// escapes status's bytes: if CheckI4's own formatting ever
			// changes, this setup check -- not a false negative further
			// down -- is what fails first.
			quotedStatus := fmt.Sprintf("%q", status)
			if !strings.Contains(i4detail, quotedStatus) {
				t.Fatalf("test setup invalid: CheckI4's own detail %q does not embed the %%q-quoted status %q -- CheckI4's behavior changed, re-derive this regression", i4detail, quotedStatus)
			}

			// The real production classification step: the same
			// classifyChildStderr call runRestartTrackingStatus's
			// !sawStatus branch makes against a resumed child's captured
			// stderr, given a representative k2TagResumeStage-shaped
			// line (internal/engine's shimEngine.Resume), not a
			// hardcoded stand-in for its output.
			const stderrLine = `engine-harness: action "resume" on engine "engine-adapter" failed: k2-resume-stage=recover class=deadline: boom`
			resumeStage := classifyChildStderr(stderrLine)
			const wantResumeStage = "engine-harness: action failed (op=resume engine=engine-adapter stage=recover class=deadline)"
			if resumeStage != wantResumeStage {
				t.Fatalf("test setup invalid: classifyChildStderr(%q) = %q, want %q -- the production classifier changed, re-derive this regression", stderrLine, resumeStage, wantResumeStage)
			}

			home := t.TempDir()
			worktree := filepath.Join(home, "worktree")
			if err := os.Mkdir(worktree, 0o700); err != nil {
				t.Fatal(err)
			}
			rec := &RunRecord{Pass: false, FailedInvariant: "I2", Detail: "dirty worktree", InvariantResults: map[string]bool{"I4": false, "I5": true}}
			evidence := k2FailureEvidence(rec, home, worktree, resumeStage)

			for _, leaked := range []string{status, quotedStatus, i4detail, "boom"} {
				if strings.Contains(evidence, leaked) {
					t.Errorf("k2FailureEvidence leaked %q into: %q", leaked, evidence)
				}
			}
			if !strings.Contains(evidence, "resume_stage="+resumeStage) {
				t.Errorf("k2FailureEvidence missing the allowlisted resume_stage: %q", evidence)
			}
		})
	}
}

// TestClassifyChildStderr_ResumeStage exercises classifyChildStderr (via
// classifyActionFailure's new classifyResumeStage branch) against the exact
// shape internal/engine's shimEngine.Resume now produces for every one of
// its own non-cleanup steps (k2TagResumeStage, harness_engine_shim_test.go)
// crossed with every error class k2ResumeStageClass can report, proving
// each step is discriminated and that none of the wrapped error's own text
// ("boom", a stand-in for a path or other attempt-specific content a real
// stage failure could carry) ever reaches the returned label. It also
// proves the leftover-cleanup EPERM shape is unaffected (still decomposed
// by the pre-existing classifyCleanupEPerm, never this new branch), and
// that unrecognized stage/class values and other malformed input fall back
// to the generic, content-free label instead of a partial match -- this
// package's own non-spawning, deterministic regression for the real
// classification Factory #100 asks for.
func TestClassifyChildStderr_ResumeStage(t *testing.T) {
	for _, stage := range []string{"open", "read-attempt", "reset", "commit-record", "recover", "settle"} {
		for _, class := range []string{"deadline", "EPERM", "ESRCH", "no-rows", "not-exist", "error"} {
			line := fmt.Sprintf(`engine-harness: action "resume" on engine "engine-adapter" failed: k2-resume-stage=%s class=%s: boom`, stage, class)
			got := classifyChildStderr(line)
			want := fmt.Sprintf("engine-harness: action failed (op=resume engine=engine-adapter stage=%s class=%s)", stage, class)
			if got != want {
				t.Errorf("classifyChildStderr(%q) = %q, want %q", line, got, want)
			}
			if strings.Contains(got, "boom") {
				t.Errorf("classifyChildStderr(%q) = %q leaked the wrapped error's own text", line, got)
			}
		}
	}

	// The one leftover-cleanup shape TagCleanupFailure leaves untagged --
	// the agent-role group signal EPERM -- must still decompose via the
	// pre-existing classifyCleanupEPerm, not this new branch or
	// classifyCleanupStage below -- no regression from adding
	// actionFailureResumeStagePattern.
	cleanupLine := `engine-harness: action "resume" on engine "engine-adapter" failed: signaling pid 4242 (role="agent"): operation not permitted`
	if got, want := classifyChildStderr(cleanupLine), `engine-harness: action failed (op=resume engine=engine-adapter role=agent pgid=4242 errno=EPERM)`; got != want {
		t.Errorf("classifyChildStderr(%q) = %q, want %q", cleanupLine, got, want)
	}

	// A forged tag nested inside the wrapped error's own tail (the
	// stand-in for arbitrary attempt-specific content a real stage
	// failure could carry) must never surface: only the outer, actually
	// matched stage/class is ever reported, and none of the inner fake
	// tag's own fields ("recover", "EPERM" from the inner match, "boom")
	// leak into it.
	nestedLine := `engine-harness: action "resume" on engine "engine-adapter" failed: k2-resume-stage=open class=error: engine-harness: action "resume" on engine "engine-adapter" failed: k2-resume-stage=recover class=EPERM: boom`
	if got, want := classifyChildStderr(nestedLine), `engine-harness: action failed (op=resume engine=engine-adapter stage=open class=error)`; got != want {
		t.Errorf("classifyChildStderr(%q) = %q, want %q", nestedLine, got, want)
	} else if strings.Contains(got, "recover") || strings.Contains(got, "boom") {
		t.Errorf("classifyChildStderr(%q) = %q leaked the nested fake tag", nestedLine, got)
	}

	for _, tc := range []struct{ name, line string }{
		{"unrecognized stage", `engine-harness: action "resume" on engine "engine-adapter" failed: k2-resume-stage=bogus class=error: boom`},
		{"unrecognized class", `engine-harness: action "resume" on engine "engine-adapter" failed: k2-resume-stage=open class=bogus: boom`},
		{"missing class", `engine-harness: action "resume" on engine "engine-adapter" failed: k2-resume-stage=open: boom`},
		{"wrong action", `engine-harness: action "cancel" on engine "engine-adapter" failed: k2-resume-stage=open class=error: boom`},
		{"wrong engine", `engine-harness: action "resume" on engine "sqlitesm" failed: k2-resume-stage=open class=error: boom`},
		{"unrecognized stage, oversized tail", `engine-harness: action "resume" on engine "engine-adapter" failed: k2-resume-stage=bogus class=error: ` + strings.Repeat("A", 8192)},
		{"unrecognized stage, control characters", "engine-harness: action \"resume\" on engine \"engine-adapter\" failed: k2-resume-stage=bogus class=error: \x00\x01\x02secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyChildStderr(tc.line)
			if strings.Contains(got, "stage=") {
				t.Errorf("classifyChildStderr(%q) = %q, want the generic fallback, not a partial stage match", tc.line, got)
			}
			if strings.Contains(got, "boom") || strings.Contains(got, "secret") || strings.Contains(got, "AAAA") {
				t.Errorf("classifyChildStderr(%q) = %q leaked the wrapped error's own text", tc.line, got)
			}
		})
	}
}

// TestClassifyChildStderr_CleanupStage is the regression for Factory
// #100's K2 cleanup classification gap: every leftover-cleanup failure
// KillLeftoverProcesses can return other than the one agent-role EPERM
// shape classifyCleanupEPerm already decomposes previously fell through,
// untagged, to classifyChildStderr's generic "unrecognized diagnostic"
// fallback -- indistinguishable from any other Resume failure. With
// TagCleanupFailure and actionFailureCleanupStagePattern in place, each of
// CleanupFailureClass's bounded classes now decomposes to its own label,
// and the wrapped error's own text never leaks through.
func TestClassifyChildStderr_CleanupStage(t *testing.T) {
	for _, class := range []string{"deadline", "identity", "evidence", "child-evidence", "other"} {
		line := fmt.Sprintf(`engine-harness: action "resume" on engine "engine-adapter" failed: cleanup-stage=%s: boom`, class)
		got := classifyChildStderr(line)
		want := fmt.Sprintf("engine-harness: action failed (op=resume engine=engine-adapter cleanup=%s)", class)
		if got != want {
			t.Errorf("classifyChildStderr(%q) = %q, want %q", line, got, want)
		}
		if strings.Contains(got, "boom") {
			t.Errorf("classifyChildStderr(%q) = %q leaked the wrapped error's own text", line, got)
		}
	}

	for _, tc := range []struct{ name, line string }{
		{"unrecognized class", `engine-harness: action "resume" on engine "engine-adapter" failed: cleanup-stage=bogus: boom`},
		{"missing class", `engine-harness: action "resume" on engine "engine-adapter" failed: cleanup-stage=: boom`},
		{"wrong action", `engine-harness: action "cancel" on engine "engine-adapter" failed: cleanup-stage=evidence: boom`},
		{"wrong engine", `engine-harness: action "resume" on engine "sqlitesm" failed: cleanup-stage=evidence: boom`},
		{"control characters", "engine-harness: action \"resume\" on engine \"engine-adapter\" failed: cleanup-stage=bogus: \x00\x01\x02secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyChildStderr(tc.line)
			if strings.Contains(got, "cleanup=") {
				t.Errorf("classifyChildStderr(%q) = %q, want the generic fallback, not a partial cleanup-stage match", tc.line, got)
			}
			if strings.Contains(got, "boom") || strings.Contains(got, "secret") {
				t.Errorf("classifyChildStderr(%q) = %q leaked the wrapped error's own text", tc.line, got)
			}
		})
	}
}

// TestCapturedStderr_AwaitedTwiceAddsNoSecondTimeout is the regression for
// review pass 2's question: runRestartTrackingStatus's !sawStatus branch
// now calls stderr.awaited() twice -- once inside the pre-existing
// stderrSuffix(stderr) call, once directly for resumeStageClass -- and
// this proves the second call adds no new wait. done is closed exactly
// once, by drain's own deferred close, so every awaited() call after the
// first only ever receives from an already-closed channel, which Go
// defines as an immediate, non-blocking receive; it never re-arms
// childStderrDrainTimeout or re-runs drain. Uses a real os.Pipe (no
// process spawned) so drain's own goroutine runs exactly as it does in
// production, just without startChild's child process.
func TestCapturedStderr_AwaitedTwiceAddsNoSecondTimeout(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	cs := newCapturedStderr(4096)
	go cs.drain(r)
	if _, err := w.Write([]byte("boom\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	cs.signalExited()

	first := cs.awaited()
	start := time.Now()
	second := cs.awaited()
	elapsed := time.Since(start)
	if elapsed > 50*time.Millisecond {
		t.Errorf("second awaited() call took %s, want near-instant -- it must not wait on childStderrDrainTimeout (%s) again", elapsed, childStderrDrainTimeout)
	}
	if first != second {
		t.Errorf("awaited() returned %q then %q, want the same capture both times", first, second)
	}
	if first != "boom" {
		t.Errorf("awaited() = %q, want %q", first, "boom")
	}
}
