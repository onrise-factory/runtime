package procs

import (
	"bytes"
	"context"
	"testing"
	"time"
)

func TestSaveIdentities_ThenLoadIdentities_RoundTrips(t *testing.T) {
	want := []Identity{
		{PID: 111, StartTime: 222, GroupID: 111},
		{PID: 333, StartTime: 444, GroupID: 333},
	}

	var buf bytes.Buffer
	if err := SaveIdentities(&buf, want); err != nil {
		t.Fatalf("SaveIdentities: %v", err)
	}

	got, err := LoadIdentities(&buf)
	if err != nil {
		t.Fatalf("LoadIdentities: %v", err)
	}

	if len(got) != len(want) {
		t.Fatalf("LoadIdentities returned %d identities, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("identity #%d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestFindStale_ReturnsOnlyAliveMatchingRecords(t *testing.T) {
	alive := Identity{PID: 10, StartTime: 100, GroupID: 10}
	mismatched := Identity{PID: 20, StartTime: 200, GroupID: 20}
	dead := Identity{PID: 30, StartTime: 300, GroupID: 30}

	table := map[int]Identity{
		10: alive,
		20: {PID: 20, StartTime: 999, GroupID: 20}, // live process, different start time
	}
	lookup := fakeLookup(table)

	got, err := FindStale([]Identity{alive, mismatched, dead}, lookup)
	if err != nil {
		t.Fatalf("FindStale: %v", err)
	}

	if len(got) != 1 || got[0] != alive {
		t.Fatalf("FindStale = %+v, want only %+v", got, alive)
	}
}

func TestFindStale_ExcludesPIDWithDifferentStartTime(t *testing.T) {
	recorded := Identity{PID: 42, StartTime: 1000, GroupID: 42}
	table := map[int]Identity{
		42: {PID: 42, StartTime: 2000, GroupID: 42},
	}

	got, err := FindStale([]Identity{recorded}, fakeLookup(table))
	if err != nil {
		t.Fatalf("FindStale: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("FindStale = %+v, want none (start time mismatch)", got)
	}
}

func TestFindStale_ExcludesDeadPID(t *testing.T) {
	recorded := Identity{PID: 99, StartTime: 1, GroupID: 99}

	got, err := FindStale([]Identity{recorded}, fakeLookup(map[int]Identity{}))
	if err != nil {
		t.Fatalf("FindStale: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("FindStale = %+v, want none (PID not found)", got)
	}
}

func TestStopIdentity_SignalsTheRecordedGroup(t *testing.T) {
	h, _ := startReadyHelper(t, "sleep-ignore-term")
	id := h.identity

	// Detach from the Handle: StopIdentity must work from Identity data
	// alone, as it would after a restart with no live Handle. Reap the
	// process ourselves once it exits so it never leaks into the test run.
	done := make(chan struct{})
	go func() {
		_, _ = h.Wait()
		close(done)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := StopIdentity(ctx, id, StopOptions{Grace: 200 * time.Millisecond}); err != nil {
		t.Fatalf("StopIdentity: %v", err)
	}
	if !processGone(id.PID) {
		t.Errorf("process %d still alive after StopIdentity", id.PID)
	}

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("Handle.Wait() did not observe exit within 5s")
	}
}

func fakeLookup(table map[int]Identity) ProcessLookup {
	return func(pid int) (Identity, error) {
		id, ok := table[pid]
		if !ok {
			return Identity{}, ErrProcessNotFound
		}
		return id, nil
	}
}
