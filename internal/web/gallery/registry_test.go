package gallery

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// wantDataGroupEntries is verification.md's pinned observable contract for
// GET /g/data: the exact ten entries, in this order. Neither
// TestCoverage_AllComponentsRegistered (which only checks that a
// registered name prefix matches an exported component function) nor
// TestGolden_MatchesTestdata (which iterates whatever entries currently
// exist) would fail if a required variant and its golden file were both
// deleted together; this test exists to catch exactly that.
var wantDataGroupEntries = []string{
	"DataTable/normal",
	"DataTable/long-cell",
	"Pagination/first",
	"Pagination/middle",
	"Pagination/last",
	"FilterBar/empty",
	"FilterBar/with-values",
	"EmptyState/no-runs-yet",
	"EmptyState/page-failed-to-load",
	"ErrorState/github-unreachable",
}

func TestDataGroupEntries_PinnedSetWithGoldens(t *testing.T) {
	var got []string
	for _, e := range Entries {
		if e.Group == "data" {
			got = append(got, e.Name)
		}
	}

	if len(got) != len(wantDataGroupEntries) {
		t.Fatalf("data group has %d entries, want %d: got %v, want %v", len(got), len(wantDataGroupEntries), got, wantDataGroupEntries)
	}
	for i, want := range wantDataGroupEntries {
		if got[i] != want {
			t.Errorf("data group entry %d = %q, want %q (full order: got %v, want %v)", i, got[i], want, got, wantDataGroupEntries)
		}
	}

	for _, name := range wantDataGroupEntries {
		fname := strings.ReplaceAll(name, "/", "_") + ".html"
		path := filepath.Join("testdata", "data", fname)
		if _, err := os.Stat(path); err != nil {
			t.Errorf("missing golden file for %q at %s: %v", name, path, err)
		}
	}
}
