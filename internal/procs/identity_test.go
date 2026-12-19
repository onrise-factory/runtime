package procs

import (
	"bytes"
	"context"
	"errors"
	"os"
	"syscall"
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
	id := h.Identity()
	t.Cleanup(func() { killAndReap(t, id.PID) })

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

func TestStopIdentity_RefusesMismatchedStartTime_DoesNotSignal(t *testing.T) {
	h, _ := startReadyHelper(t, "sleep-ignore-term")
	ensureHandleCleanup(t, h)

	stale := h.Identity()
	stale.StartTime++ // pretend the recorded start time no longer matches

	err := StopIdentity(context.Background(), stale, StopOptions{Grace: 50 * time.Millisecond})
	if !errors.Is(err, ErrStaleIdentity) {
		t.Fatalf("StopIdentity with mismatched start time: err = %v, want ErrStaleIdentity", err)
	}
	if processGone(h.Identity().PID) {
		t.Fatalf("process %d was signalled despite a start-time mismatch", h.Identity().PID)
	}
}

// TestStopIdentity_RefusesZeroGroupID and TestStopIdentity_RefusesOwnProcessGroup
// are verification tests, not failing-first regression tests: the bug
// they guard against is StopIdentity sending a real SIGTERM/SIGKILL to
// group id 0 or to this test binary's own process group, which would hit
// the test runner itself. Demonstrating the unfixed behavior would mean
// actually sending that signal, so the guard (validateGroupID in
// stopGroup) was implemented first and these tests confirm it blocks the
// signal rather than reproducing the hazard.
func TestStopIdentity_RefusesZeroGroupID(t *testing.T) {
	self, err := DefaultLookup(os.Getpid())
	if err != nil {
		t.Fatalf("DefaultLookup(self): %v", err)
	}
	self.GroupID = 0

	if err := StopIdentity(context.Background(), self, StopOptions{}); !errors.Is(err, ErrUnsafeGroup) {
		t.Fatalf("StopIdentity with GroupID=0: err = %v, want ErrUnsafeGroup", err)
	}
}

func TestStopIdentity_RefusesOwnProcessGroup(t *testing.T) {
	self, err := DefaultLookup(os.Getpid())
	if err != nil {
		t.Fatalf("DefaultLookup(self): %v", err)
	}
	ownPgid, err := syscall.Getpgid(0)
	if err != nil {
		t.Fatalf("Getpgid: %v", err)
	}
	self.GroupID = ownPgid

	if err := StopIdentity(context.Background(), self, StopOptions{}); !errors.Is(err, ErrUnsafeGroup) {
		t.Fatalf("StopIdentity with own process group: err = %v, want ErrUnsafeGroup", err)
	}
}

func TestStopIdentity_RefusesRecordWithGroupIDNotEqualToPID(t *testing.T) {
	target, _ := startReadyHelper(t, "sleep-ignore-term")
	ensureHandleCleanup(t, target)
	other, _ := startReadyHelper(t, "sleep-ignore-term")
	ensureHandleCleanup(t, other)

	// A record this package never produces itself: GroupID points at a
	// different, real, live group than the one its own PID leads.
	forged := Identity{
		PID:       target.Identity().PID,
		StartTime: target.Identity().StartTime,
		GroupID:   other.Identity().GroupID,
	}

	// Bounded, not context.Background(): demonstrating this against the
	// unfixed code actually signals the other group, and nothing reaps it
	// concurrently here, so an unbounded context would hang this test on
	// the resulting zombie (as pollGroupEmptyNoDeadline waits only on
	// ctx.Done()) instead of simply failing the assertion below.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := StopIdentity(ctx, forged, StopOptions{Grace: 50 * time.Millisecond}); !errors.Is(err, ErrStaleIdentity) {
		t.Fatalf("StopIdentity with GroupID != PID: err = %v, want ErrStaleIdentity", err)
	}
	if processGone(other.Identity().PID) {
		t.Fatalf("the other group was signalled despite the record naming a different PID")
	}
	if processGone(target.Identity().PID) {
		t.Fatalf("the target process was signalled despite the group mismatch")
	}
}

func TestStopIdentity_RefusesPIDNoLongerLeadingItsGroup(t *testing.T) {
	other, _ := startReadyHelper(t, "sleep-ignore-term")
	target := startReadyHelperJoiningGroup(t, other.Identity().GroupID)

	// Cleanups run LIFO: target's own group id is stale once it joins
	// other's group, so signalling it alone would miss target entirely.
	// Register target's cleanup first so other's (registered second, so
	// it runs first) kills the whole real group — target included —
	// before target's cleanup tries to reap it.
	ensureHandleCleanup(t, target)
	ensureHandleCleanup(t, other)

	// Internally consistent (GroupID == PID, as this package always
	// records at Start), but the process has since moved into another
	// group: StopIdentity must re-check the live group, not just trust
	// the record.
	stale := Identity{
		PID:       target.Identity().PID,
		StartTime: target.Identity().StartTime,
		GroupID:   target.Identity().PID,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := StopIdentity(ctx, stale, StopOptions{Grace: 50 * time.Millisecond}); !errors.Is(err, ErrStaleIdentity) {
		t.Fatalf("StopIdentity with PID no longer leading its group: err = %v, want ErrStaleIdentity", err)
	}
	if processGone(other.Identity().PID) {
		t.Fatalf("the group target joined was signalled despite the leadership mismatch")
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
