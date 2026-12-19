package gallery

import "testing"

func TestTranscriptTailFixture_Shape(t *testing.T) {
	lines := transcriptTailFixture()

	if len(lines) != 500 {
		t.Fatalf("transcriptTailFixture: got %d lines, want 500", len(lines))
	}
	for i, line := range lines {
		if len(line) != 2000 {
			t.Fatalf("transcriptTailFixture: line %d has %d chars, want 2000", i, len(line))
		}
	}
}
