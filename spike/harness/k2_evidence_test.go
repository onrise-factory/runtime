package harness

import (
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
			detail := k2FailureEvidence(rec, home, worktree)
			for _, want := range tc.want {
				if !strings.Contains(detail, want) {
					t.Errorf("failure detail %q missing %q", detail, want)
				}
			}
			if rec.Detail != "dirty worktree" {
				t.Errorf("record detail changed: %q", rec.Detail)
			}
		})
	}
}
