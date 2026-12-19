package gallery

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestGolden_MatchesTestdata(t *testing.T) {
	for _, e := range Entries {
		t.Run(e.Group+"/"+e.Name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := e.Render().Render(context.Background(), &buf); err != nil {
				t.Fatalf("render %s: %v", e.Name, err)
			}

			fname := strings.ReplaceAll(e.Name, "/", "_") + ".html"
			path := filepath.Join("testdata", e.Group, fname)
			assertGolden(t, path, buf.Bytes())
		})
	}
}
