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
// CheckI4's own unvalidated %q status text (a string the runtime-under-test
// child fully controls over fd 3 -- killpoint.go's Announcer.Status,
// invariant.go's CheckI4) and exit-description prose, even when I2 (not
// I4) is the invariant this evidence line exists for. It drives the real,
// unmodified, non-spawning CheckI4 with a poll func returning malformed,
// oversized, and forged ("fake tag") status strings -- including one
// shaped exactly like a legitimate resume-stage classification -- proving
// (a) i4detail genuinely embeds that status verbatim (the risk is real,
// not already mitigated inside CheckI4 itself) and (b) k2FailureEvidence's
// own output never contains that status, i4detail, or any substring of
// either, no matter what resumeStage it is given, as long as resumeStage
// itself stays within classifyChildStderr's bounded output -- exactly the
// contract runOneAttempt's call site now upholds by construction (it binds
// resumeStage only to runRestartTrackingStatus's separate
// resumeStageClass return value, never to i4detail).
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
			if !strings.Contains(i4detail, status) {
				t.Fatalf("test setup invalid: CheckI4's own detail %q does not embed the status %q -- CheckI4's behavior changed, re-derive this regression", i4detail, status)
			}

			// A legitimate, bounded classification, built with no path
			// through i4detail or status at all -- exactly the shape
			// runOneAttempt's own call site now produces.
			const resumeStage = "engine-harness: action failed (op=resume engine=engine-adapter stage=recover class=deadline)"

			home := t.TempDir()
			worktree := filepath.Join(home, "worktree")
			if err := os.Mkdir(worktree, 0o700); err != nil {
				t.Fatal(err)
			}
			rec := &RunRecord{Pass: false, FailedInvariant: "I2", Detail: "dirty worktree", InvariantResults: map[string]bool{"I4": false, "I5": true}}
			evidence := k2FailureEvidence(rec, home, worktree, resumeStage)

			if strings.Contains(evidence, status) {
				t.Errorf("k2FailureEvidence leaked the malicious status %q into: %q", status, evidence)
			}
			if strings.Contains(evidence, i4detail) {
				t.Errorf("k2FailureEvidence leaked CheckI4's own i4detail prose %q into: %q", i4detail, evidence)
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

	// The leftover-cleanup EPERM shape resume's own call site leaves
	// untagged (see k2TagResumeStage's cleanup call-site comment) must
	// still decompose via the pre-existing classifyCleanupEPerm, not this
	// new branch -- no regression from adding actionFailureResumeStagePattern.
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
