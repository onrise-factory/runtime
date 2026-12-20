package csfs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadRejectsUnsupportedTrigger(t *testing.T) {
	for _, tc := range []struct{ source, event string }{{"other", "issue_opened"}, {"github", "other"}} {
		t.Run(tc.source+"/"+tc.event, func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range []string{"software-factory.yaml", "agents/lead/agent.md"} {
				data, err := os.ReadFile(filepath.Join("testdata/valid/linear-two-stage", name)) //nolint:gosec // fixed test fixture paths
				if err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0600); err != nil { //nolint:gosec // temporary test directory
					t.Fatal(err)
				}
			}
			path := filepath.Join(dir, "triggers/start/trigger.md")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			data := "---\non:\n  - source: " + tc.source + "\n    event: " + tc.event + "\n---\nStart.\n"
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			_, errs, unsupported, err := Load(dir, t.TempDir())
			if err != nil || len(errs) > 0 {
				t.Fatalf("Load validation = %v, %v", err, errs)
			}
			if len(unsupported) != 1 || !strings.Contains(unsupported[0].String(), "unsupported:") {
				t.Fatalf("Load unsupported = %v", unsupported)
			}
		})
	}
}
