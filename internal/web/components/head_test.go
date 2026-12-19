package components

import (
	"strings"
	"testing"
)

func TestHead_HtmxConfigMetaPrecedesHtmxScript(t *testing.T) {
	got := render(t, Head(HeadProps{Title: "ONRISE"}))

	meta := strings.Index(got, `name="htmx-config"`)
	script := strings.Index(got, "vendor/htmx/htmx.min.js")
	if meta == -1 {
		t.Fatalf("Head: missing htmx-config meta tag, got: %s", got)
	}
	if script == -1 {
		t.Fatalf("Head: missing vendored htmx script, got: %s", got)
	}
	if meta > script {
		t.Errorf("Head: htmx-config meta (%d) must precede the htmx script (%d), got: %s", meta, script, got)
	}
}
