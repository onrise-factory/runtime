package harness

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
			if !strings.Contains(detail, "resume_detail=none") {
				t.Errorf("failure detail %q missing default resume_detail", detail)
			}
			if rec.Detail != "dirty worktree" {
				t.Errorf("record detail changed: %q", rec.Detail)
			}
		})
	}
}

// TestK2FailureEvidenceReportsResumeDetail proves k2FailureEvidence passes
// its resumeDetail argument through verbatim (the non-empty case) instead
// of always collapsing to the "none" default -- the half of Factory #100's
// discriminator gap that lives in this package, once the resumed child's
// own stderr has already been reduced to a bounded classification by
// classifyChildStderr (see TestClassifyChildStderr_ResumeStage below).
func TestK2FailureEvidenceReportsResumeDetail(t *testing.T) {
	home := t.TempDir()
	worktree := filepath.Join(home, "worktree")
	if err := os.Mkdir(worktree, 0o700); err != nil {
		t.Fatal(err)
	}
	rec := &RunRecord{Pass: false, FailedInvariant: "I2", Detail: "dirty worktree", InvariantResults: map[string]bool{"I4": false, "I5": true}}
	const want = "engine-harness: action failed (op=resume engine=engine-adapter stage=open class=EPERM)"
	detail := k2FailureEvidence(rec, home, worktree, want)
	if !strings.Contains(detail, "resume_detail="+want) {
		t.Errorf("failure detail %q missing resume_detail=%q", detail, want)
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

	for _, tc := range []struct{ name, line string }{
		{"unrecognized stage", `engine-harness: action "resume" on engine "engine-adapter" failed: k2-resume-stage=bogus class=error: boom`},
		{"unrecognized class", `engine-harness: action "resume" on engine "engine-adapter" failed: k2-resume-stage=open class=bogus: boom`},
		{"missing class", `engine-harness: action "resume" on engine "engine-adapter" failed: k2-resume-stage=open: boom`},
		{"wrong action", `engine-harness: action "cancel" on engine "engine-adapter" failed: k2-resume-stage=open class=error: boom`},
		{"wrong engine", `engine-harness: action "resume" on engine "sqlitesm" failed: k2-resume-stage=open class=error: boom`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyChildStderr(tc.line)
			if strings.Contains(got, "stage=") {
				t.Errorf("classifyChildStderr(%q) = %q, want the generic fallback, not a partial stage match", tc.line, got)
			}
			if strings.Contains(got, "boom") {
				t.Errorf("classifyChildStderr(%q) = %q leaked the wrapped error's own text", tc.line, got)
			}
		})
	}
}
