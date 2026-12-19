package components

import (
	"strings"
	"testing"
)

func TestTranscriptTail_RendersOneDivPerLine(t *testing.T) {
	lines := []string{"first line", "second line", "third line"}

	got := render(t, TranscriptTail(TranscriptTailProps{Lines: lines}))

	if !strings.Contains(got, `<pre class="transcript-tail">`) {
		t.Fatalf("TranscriptTail: missing <pre class=\"transcript-tail\">, got: %s", got)
	}
	if n := strings.Count(got, `class="transcript-line"`); n != len(lines) {
		t.Errorf("TranscriptTail: got %d .transcript-line elements, want %d, got: %s", n, len(lines), got)
	}

	firstIdx := strings.Index(got, lines[0])
	secondIdx := strings.Index(got, lines[1])
	thirdIdx := strings.Index(got, lines[2])
	if firstIdx == -1 || secondIdx == -1 || thirdIdx == -1 {
		t.Fatalf("TranscriptTail: missing one or more lines, got: %s", got)
	}
	if firstIdx >= secondIdx || secondIdx >= thirdIdx {
		t.Errorf("TranscriptTail: lines out of order, got: %s", got)
	}
}
