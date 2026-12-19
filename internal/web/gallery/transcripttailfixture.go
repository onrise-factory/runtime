package gallery

import (
	"fmt"
	"strings"
)

// transcriptTailFixture generates 500 lines of 2000 characters each, used
// to exercise TranscriptTail's scroll and wrap behavior at realistic scale.
func transcriptTailFixture() []string {
	lines := make([]string, 500)
	for i := range lines {
		prefix := fmt.Sprintf("line %04d: ", i)
		lines[i] = prefix + strings.Repeat("x", 2000-len(prefix))
	}
	return lines
}
