package components

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/a-h/templ"
)

func render(t *testing.T, c templ.Component) string {
	t.Helper()
	var buf bytes.Buffer
	if err := c.Render(context.Background(), &buf); err != nil {
		t.Fatalf("Render: %v", err)
	}
	return buf.String()
}

func TestButton_Variants(t *testing.T) {
	cases := []struct {
		variant string
	}{
		{"primary"},
		{"secondary"},
		{"outline"},
		{"ghost"},
		{"destructive"},
	}

	for _, tc := range cases {
		t.Run(tc.variant, func(t *testing.T) {
			got := render(t, Button("Save", tc.variant))

			if !strings.Contains(got, `class="btn"`) {
				t.Errorf("Button(%q) missing btn class, got: %s", tc.variant, got)
			}
			if !strings.Contains(got, `data-variant="`+tc.variant+`"`) {
				t.Errorf("Button(%q) missing data-variant attribute, got: %s", tc.variant, got)
			}
			if !strings.Contains(got, ">Save<") {
				t.Errorf("Button(%q) missing label text, got: %s", tc.variant, got)
			}
		})
	}
}
