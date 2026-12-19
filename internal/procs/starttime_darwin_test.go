//go:build darwin

package procs

import (
	"os"
	"testing"
	"time"
)

func TestStartTime_CurrentProcess_MatchesRepeatedRead(t *testing.T) {
	pid := os.Getpid()

	first, err := readStartTime(pid)
	if err != nil {
		t.Fatalf("readStartTime: %v", err)
	}

	time.Sleep(5 * time.Millisecond)

	second, err := readStartTime(pid)
	if err != nil {
		t.Fatalf("readStartTime (second read): %v", err)
	}

	if first != second {
		t.Errorf("readStartTime(%d) = %d then %d, want equal for the same still-running process", pid, first, second)
	}
}
